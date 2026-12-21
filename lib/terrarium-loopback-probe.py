"""Probe the TCP connections of the terrarium-loopback check.

The check runs this script in a network namespace that holds the
nftables tables of the terrarium VM. Each server sends its name to each
client that connects and closes the connection. The fake Envoy listens
on each port that the nat_output chain of the daemon redirects to. So
the name that a client reads tells which server took the connection.
The script prints one line for each connection that ends at another
server than the one it expects and exits 1 when it prints such a line.
"""

import socket
import sys
import threading

V4 = socket.AF_INET
V6 = socket.AF_INET6

# The servers, as (family, address, port, name). The DNS proxy of the
# daemon listens on 127.0.0.1 and CoreDNS on 127.0.0.53, as on the VM.
SERVERS = [
    *[(V4, "127.0.0.1", port, "envoy") for port in (15001, 15080, 15443)],
    *[(V6, "::1", port, "envoy") for port in (15001, 15080, 15443)],
    (V4, "127.0.0.1", 53, "dns-proxy"),
    (V4, "127.0.0.53", 53, "coredns"),
    (V4, "127.0.0.1", 8080, "app"),
    (V6, "::1", 8080, "app6"),
    (V4, "127.0.0.1", 80, "web"),
    (V4, "192.0.2.1", 8080, "other"),
]

# The connections, as (family, address, port, the server that must take
# the connection). `refused` means that connect() must fail with
# ECONNREFUSED.
CASES = [
    (V4, "127.0.0.1", 8081, "refused"),
    (V6, "::1", 8081, "refused"),
    (V4, "127.0.0.2", 8080, "refused"),
    (V4, "127.0.0.1", 8080, "app"),
    (V6, "::1", 8080, "app6"),
    (V4, "127.0.0.1", 80, "web"),
    # A DNS query over TCP to CoreDNS still reaches the DNS proxy.
    (V4, "127.0.0.53", 53, "dns-proxy"),
    # A connection to an address of the VM outside loopback still reaches
    # Envoy.
    (V4, "192.0.2.1", 8080, "envoy"),
]


def serve(family: int, address: str, port: int, name: str) -> None:
    """Listen on the address and port, and send the name to each client."""
    sock = socket.socket(family, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if family == V6:
        sock.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    sock.bind((address, port))
    sock.listen()

    def loop() -> None:
        while True:
            conn, _ = sock.accept()
            conn.sendall(name.encode())
            conn.close()

    threading.Thread(target=loop, daemon=True).start()


def connect(family: int, address: str, port: int) -> str:
    """Return the name of the server that took the connection.

    A connection that no server took returns `refused` for
    ECONNREFUSED, or the name of the error class for another error.
    """
    with socket.socket(family, socket.SOCK_STREAM) as sock:
        sock.settimeout(5)
        try:
            sock.connect((address, port))
            return sock.recv(64).decode() or "closed"
        except ConnectionRefusedError:
            return "refused"
        except OSError as err:
            return type(err).__name__


def main() -> int:
    for server in SERVERS:
        serve(*server)
    failed = False
    for family, address, port, want in CASES:
        got = connect(family, address, port)
        if got != want:
            failed = True
            print(f"[{address}]:{port}: got {got}, want {want}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
