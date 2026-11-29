package engine

// SocketMark is set (Linux) on every socket the engine opens itself while a TUN is active. The policy
// routing installed by the TUN layer sends marked packets through the main table (physical network).
const SocketMark = 0x1c6e
