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

1. The client establishes a standard **TLS 1.3** connection to the server using the server's real certificate (validated via system root CAs, or via SPKI SHA-256 `pin` for self-signed certificates). ALPN negotiates `http/1.1`.
2. Both sides export 32 bytes of TLS keying material (`EKM`) via RFC 5705 / TLS 1.3 Exporter:
   - Label: `"EXPORTER-snowlink-tcp-auth"`
   - Context: empty
   - Length: 32 bytes
3. Immediately after the TLS handshake, the client computes and sends a 32-byte authentication token inside the encrypted TLS stream:
   ```
   Token = HMAC-SHA256(AuthKey, "snowlink v2 tcp" || EKM)
   ```
4. **Server verification**:
   - The server compares the first 32 bytes against each configured user's expected `Token` (bound to this specific TLS session's `EKM`, preventing replay across connections).
   - **Match**: the connection transitions into the snowlink multiplex session (Section 2). The server sends its initial frame so the client can confirm authentication.
   - **Mismatch / timeout**: the server replays the buffered bytes transparently to `cover.upstream` (an ordinary HTTP/1.1 website) or serves a fallback 404 response. Active probers without a valid key observe a standard HTTPS website.

### 1.3 QUIC / UDP Carrier Handshake

1. The client establishes a QUIC connection to the server using the same TLS certificate and ALPN `"h3"`.
2. The client opens a bidirectional control stream and authenticates with a timestamped HMAC derived from `QUICKey` and the QUIC TLS exporter (`"snowlink quic v1"`), subject to `MaxSkew = ±120 s`.
3. The control stream also carries congestion mode negotiation (`SETCC`: BBR vs Brutal with requested `UpMbps`/`DownMbps`) and per-second sender statistics (sent/acked/lost packets and RTT) used for policing and blackhole detection.
4. Unauthenticated QUIC connections are closed after 5 seconds with `H3_NO_ERROR`.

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
| `1` | `SYN` | `Kind (1B)` + Address (for TCP/UDP) or `uint32` count (for Speed) | Open a new logical stream (optimistic; `Data` may follow immediately) |
| `2` | `FIN` | Empty | Half-close write side of stream |
| `3` | `RST` | `Code (1B)` + optional UTF-8 message | Abort stream with error code |
| `4` | `Window` | `Increment (4B BE uint32)` | Flow-control credit update (`Stream ID = 0` updates session window) |
| `5` | `Ping` | 8 bytes opaque | Keepalive / RTT probe |
| `6` | `Pong` | Echoes 8-byte Ping payload | Keepalive response |
| `7` | `Pad` | Arbitrary bytes (ignored) | Handshake & inner-TLS record padding |
| `8` | `Settings` | TLV options (reserved) | Session parameters |
| `9` | `SYNACK` | Empty | Server confirms target connection established |

### 2.2 Stream Kinds (`SYN` Payload Byte 0)

| Kind | Name | Description |
|---|---|---|
| `1` | `KindTCP` | Proxied TCP stream; followed by SOCKS5-encoded target address |
| `2` | `KindUDP` | Proxied UDP association (idle timeout 120 s) |
| `3` | `KindSpeed` | Authenticated speed-test stream for auto-mode carrier probing |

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
  - If `up` / `down` bandwidth (Mbps) is specified, that direction uses **Brutal** pacing at the configured rate, with automatic safety backoff when sustained loss > 25% or policing plateau is detected.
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
| `ports` | No | Comma-separated TCP port list | `ports=443,8443,2053` |
| `udp` | No | Comma-separated UDP ports and/or ranges (`a-b`); omitted = no UDP | `udp=443,20000-20100` |
| `hop` | No | Port-hopping interval (`30s`, `1m`, or seconds); `0` = off | `hop=20s` |
| `alt` | No | Additional server addresses (e.g. IPv6), comma-separated | `alt=[2001:db8::7]` |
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
