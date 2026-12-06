# snowlink Protocol Specification (v1)

> This document specifies the wire protocol, handshake, frame format, UDP/QUIC datagram encapsulation, share URI parameters, and adaptive subscription format of **snowlink** (corresponding to the Go client contract in [`API.md`](../API.md)).

---

## 1. Key Derivation & Authentication Handshake

Each user is provisioned with a 32-byte pre-shared key (`PSK`), encoded as unpadded base64url (43 characters) in configuration and share URIs.

### 1.1 Sub-key Derivation (`HKDF-SHA256`)

Using `HKDF-SHA256` with empty salt and 32-byte output length (`core/auth/auth.go`):

| Sub-key | `info` string | Purpose |
|---|---|---|
| `AuthKey` (32 B) | `"snowlink v2 auth"` | TCP/TLS in-tunnel authentication |
| `QUICKey` (32 B) | `"snowlink v1 quic"` | QUIC control-stream authentication |

### 1.2 TCP Carrier Handshake (Outer TLS + In-Tunnel Auth)

1. The client establishes a standard **TLS 1.3** connection (`MinVersion: TLS 1.3`, renegotiation disabled) to the server using the server's real certificate (validated via system root CAs, or via SPKI SHA-256 `pin` for self-signed certificates). The client offers ALPN `http/1.1`; the server also accepts `h2` when `cover.http2` is enabled so HTTP/2 cover probers receive native HTTP/2 fallback responses.
2. Both sides export 32 bytes of TLS keying material (`EKM`) via RFC 5705 / TLS 1.3 Exporter:
   - Label: `"EXPORTER-snowlink-tcp-auth"`
   - Context: empty
   - Length: 32 bytes
3. Immediately after the TLS handshake, the client computes and sends the authentication header with random handshake padding inside the encrypted TLS stream:
   ```
   Token  = HMAC-SHA256(AuthKey, "snowlink v2 tcp" || EKM)   # 32 bytes
   Auth   = Token (32B) || PadLen (2B BE) || Pad (PadLen bytes, 0..4096)
   ```
4. **Server verification**:
   - The server reads 32 bytes and compares against each configured user's expected `Token` (bound to this specific TLS session's `EKM`, preventing replay across connections).
   - **Match**: the server reads `PadLen` (rejecting `PadLen > 4096`), discards `Pad`, and transitions the connection into the snowlink multiplex session (Section 2). If the server's global or per-user session cap is exceeded, the server falls back to cover handling instead of exposing a distinct rejection error.
   - **Mismatch / timeout**: the server replays the buffered bytes transparently to `cover.upstream` (an ordinary HTTP/1.1 or HTTP/2 website) or serves a built-in fallback response (bounded by `limits.max_fallbacks`). Active probers without a valid key observe a standard HTTPS website.

### 1.3 QUIC / UDP Carrier Handshake

1. The client establishes a QUIC connection to the server using the same TLS certificate and ALPN `"h3"`.
2. Both sides export 32 bytes of QUIC TLS keying material (`EKM`) using label `"snowlink quic v1"`.
3. The client opens a bidirectional control stream (opening no unidirectional streams) and sends a 50-byte authentication message:
   ```
   [Version (1B = 1)][Timestamp (8B BE unix sec)][HMAC-SHA256 (32B)][CCMode (1B)][DownBps (8B BE)]
   ```
   where `HMAC-SHA256 = HMAC(QUICKey, EKM || Timestamp)` and `|Timestamp - now| <= 120 s`. `CCMode` is `0` (BBR) or `1` (Brutal).
4. **Server verification & proof**:
   - On match, the server replies on the control stream with a 32-byte proof `HMAC-SHA256(QUICKey, EKM || "server proof")` and enforces global/per-user session and Brutal rate limits.
   - On mismatch, timeout, or when a standard HTTP/3 client opens unidirectional control/QPACK streams, the server hands the QUIC connection directly to an **HTTP/3 cover server** (reverse-proxying `cover.upstream` or serving the built-in cover handler) so active HTTP/3 probers see a genuine HTTP/3 website.
5. **Control stream framing**: after authentication, both sides exchange TLV messages `[Type (1B)][Len (2B BE, <= 4096)][Payload]`:
   - `1` (`SETCC`): `[CCMode (1B)][DownBps (8B BE)]` — client updates server downlink congestion mode/rate.
   - `2` (`Stats`): per-second sender report (`dur_ms`, `sent`, `acked`, `lost`, `srtt_us`, `min_rtt_us`, `capped`) used for policing and blackhole detection.
6. **Proxy streams**: each proxied TCP, UDP, or Speed stream opens a new bidirectional QUIC stream with header:
   ```
   [Kind (1B)][Addr (SOCKS5)][HedgeID (8B BE)]
   ```
   The server replies with a 1-byte status (`0` = connected/OK, nonzero = `RST` error code from Section 2.4) before forwarding payload bytes.

---

## 2. Multiplex Frame Format (TCP Carrier)

After TCP authentication succeeds, all traffic is framed with a 7-byte header (`core/frame/frame.go`):

```
 0                   1                   2                   3
 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|   Type (1B)   |              Stream ID (4B BE)                |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|  Stream ID    |        Length (2B BE)         |  Payload ...  |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
```

- `HeaderLen` = 7 bytes
- `MaxPayload` = 16,384 bytes (for `Data` frames)
- `Stream ID` = `0` is reserved for session-level control frames (`Window`, `Ping`, `Pong`, `Pad`, `Settings`).

### 2.1 Frame Types

| Type | Name | Payload Format | Semantics |
|---|---|---|---|
| `0` | `Data` | Raw application bytes (≤ 16,384 B) | Stream payload |
| `1` | `SYN` | `Kind (1B)` + Address (`SOCKS5`) + optional `HedgeID (8B BE)` | Open a new logical stream (`Stream ID` MUST be nonzero; optimistic: `Data` may follow immediately) |
| `2` | `FIN` | Empty | Half-close write side of stream |
| `3` | `RST` | `Code (1B)` + optional UTF-8 message | Abort stream with error code |
| `4` | `Window` | `Increment (4B BE uint32)` | Flow-control credit update (`Stream ID = 0` updates session window) |
| `5` | `Ping` | 8 bytes opaque | Keepalive / RTT probe |
| `6` | `Pong` | Echoes 8-byte Ping payload | Keepalive response |
| `7` | `Pad` | Arbitrary bytes (ignored) | Handshake & inner-TLS record padding |
| `8` | `Settings` | TLV list: `[ID (2B BE)][Len (2B BE)][Val]` | Session capability & padding scheme negotiation (`1`=Version, `2`=MaxStreams, `3`=Keepalive, `4`=PadScheme target `(min, max)` pairs as 2B BE `uint16` pairs) |
| `9` | `SYNACK` | Empty | Server confirms target connection established |

### 2.2 Stream Kinds (`SYN` Payload Byte 0)

| Kind | Name | Description |
|---|---|---|
| `1` | `KindTCP` | Proxied TCP stream; followed by SOCKS5-encoded target address and optional 8-byte `HedgeID` |
| `2` | `KindUDP` | Proxied UDP association (idle timeout 120 s) |
| `3` | `KindSpeed` | Authenticated speed-test stream for auto-mode carrier probing; client writes a 4-byte BE `uint32` byte count on the stream and server responds with random/zero bytes up to 16 MiB |

### 2.3 Address Encoding (SOCKS5 Style)

Used in `SYN` (`KindTCP`) and UDP records (`core/frame/addr.go`):

| ATYP (1B) | Address Field | Port Field |
|---|---|---|
| `1` (IPv4) | 4 bytes | 2 bytes BE (`uint16`) |
| `3` (Domain) | `Len (1B)` + domain bytes (resolved by server) | 2 bytes BE (`uint16`) |
| `4` (IPv6) | 16 bytes | 2 bytes BE (`uint16`) |

### 2.4 `RST` Error Codes

| Code | Constant | Meaning |
|---|---|---|
| `0` | `CodeCancel` | Normal cancellation |
| `1` | `CodeResolve` | Target DNS resolution failed |
| `2` | `CodeRefused` | Target refused connection |
| `3` | `CodeTimeout` | Target connection timed out |
| `4` | `CodeUnreachable` | Network / host unreachable |
| `5` | `CodeForbidden` | Blocked by server outbound policy (e.g. private IP) |
| `6` | `CodeInternal` | Internal server error |
| `7` | `CodeDuplicate` | Hedged `SYN` already served by another connection |

---

## 3. UDP Associations & QUIC DATAGRAM

A UDP association supports datagrams up to 65,507 bytes and closes after 120 s of inactivity.

- **Over TCP carrier (or oversized UDP records on QUIC)**: Continuous length-prefixed records inside the `KindUDP` stream:
  ```
  [Length (2B BE) = len(Addr) + len(Payload)][Addr (SOCKS5)][Payload]
  ```
- **Over QUIC carrier (RFC 9221 DATAGRAM)**: When both peers advertise QUIC DATAGRAM support, records that fit in a single QUIC datagram are sent as unreliable datagrams:
  ```
  [Stream ID (QUIC varint)][Addr (SOCKS5)][Payload]
  ```
  This prevents head-of-line blocking for real-time UDP traffic (DNS, voice, gaming, inner HTTP/3). Oversized datagrams transparently fall back to the association stream.

---

## 4. UDP Port Hopping & Congestion Control

- **Port Hopping**: When the client URI specifies a UDP port range (e.g. `udp=443,20000-20100`, ≥ 3 contiguous ports), the client hops to a new local UDP socket and a random destination port in the set every `UDPHopInterval` (default `30s`, ±30% jitter, minimum `5s`). The server follows the client's latest peer address (`DisablePathManager`) and redirects the hop range via `iptables`/`ip6tables` `REDIRECT` rules.
- **Congestion Control (UDP/QUIC)**:
  - If `up` / `down` bandwidth (Mbps) is specified, that direction uses **Brutal** pacing at the configured rate (clamped to `[64 KiB/s, 1 TiB/s]` and capped by server/per-user `max_udp_mbps`), with automatic safety backoff to BBR when sustained loss > 20% or a policing plateau is detected.
  - Otherwise, **BBR** (loss-tolerant profile) is used with fixed 32 MiB stream / 64 MiB connection receive windows.

---

## 5. Share URI Format

```
snowlink://<key>@<host>:<port>[?<query>][#<name>]
```

| Component / Query | Required | Description | Example |
|---|---|---|---|
| `<key>` | Yes | 32-byte PSK, unpadded base64url | `q3V...` |
| `<host>` | Yes | Primary IPv4, `[IPv6]`, or domain | `example.com`, `[2001:db8::7]` |
| `<port>` | Yes | Primary TCP port | `443` |
| `ports` | No | Comma-separated TCP port list (max 16 ports) | `ports=443,8443,2053` |
| `udp` | No | Comma-separated UDP ports and/or ranges (`a-b`); omitted = no UDP | `udp=443,20000-20100` |
| `hop` | No | Port-hopping interval (`30s`, `1m`, or seconds); `0` = off | `hop=20s` |
| `alt` | No | Additional server addresses (e.g. IPv6), comma-separated (max 16 entries) | `alt=[2001:db8::7]` |
| `sni` | Conditional | TLS Server Name (defaults to `<host>`; **required** when `<host>` is an IP) | `sni=example.com` |
| `pin` | Conditional | Server cert SPKI SHA-256 (unpadded base64url); **required** for self-signed certs | `pin=47DEQpj8...` |
| `qsni` | No | QUIC SNI (defaults to `sni`) | `qsni=example.com` |
| `fp` | No | uTLS fingerprint: `chrome` (default), `firefox`, `safari`, `edge`, `ios`, `random` | `fp=chrome` |
| `udpmode` | No | `auto` (default), `off` (alias `tcp`), `force` (alias `udp`). Generators should emit `off`/`force` for compatibility. | `udpmode=off` |
| `split` | No | `1` = keep QUIC for UDP associations only when UDP is policed (`limited` state) | `split=1` |
| `up`, `down` | No | Uplink / downlink bandwidth in Mbps (enables Brutal on that direction; `0` = BBR) | `up=30&down=200` |
| `cc` | Deprecated | Parsed and ignored for backward compatibility | — |
| `#<name>` | No | URL-encoded display name | `#edge` |

Unknown query parameters MUST be ignored for forward compatibility.

---

## 6. Adaptive Subscription Format

When `subscription` is enabled on `snowlink-server`, it serves HTTPS at:

```
https://<host>:<port>/<token>[?target=<format>][&tun=1|0]
```

- Any path other than `/<token>` returns `404 Not Found`.
- `<token>` must be at least 16 characters from `[A-Za-z0-9_-]`.
- Format selection (explicit `?target=` overrides `User-Agent` detection):

| Target | `User-Agent` Keywords | Response `Content-Type` | Output Format |
|---|---|---|---|
| `clash` | `clash`, `mihomo`, `meta`, `stash` | `text/yaml; charset=utf-8` | Full mihomo YAML (`type: snowlink` proxies, `PROXY`/`AUTO` groups, private & `GEOIP,CN` direct rules) |
| `singbox` | `sing-box`, `snowbox`, `SFA/`, `SFI/`, `SFM/` | `application/json; charset=utf-8` | Full sing-box/snowbox JSON (`type: snowlink` outbound, mixed inbound; auto-adds `tun` for SFA/SFI/SFM unless overridden by `tun=0`) |
| `v2ray` | Default fallback (v2rayN, v2rayNG, etc.) | `text/plain; charset=utf-8` | Standard Base64 encoding of newline-separated `snowlink://` URIs |
| `plain` | Explicit `?target=plain` only | `text/plain; charset=utf-8` | Raw newline-separated `snowlink://` URIs (for debugging) |
