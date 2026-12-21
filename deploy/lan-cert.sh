#!/bin/sh
# Run from the backend root with OpenSSL 3+. Issue one server certificate and
# discard the signing key. Only distribute the public Waddleby-LAN.crt.
set -eu
umask 077
host=${1:?LAN hostname}
ip=${2:?Private IPv4 address}
python3 - "$host" "$ip" <<'PY'
import ipaddress, re, sys
host, raw = sys.argv[1:]
if not re.fullmatch(r"[a-z0-9-]+(?:\.[a-z0-9-]+)+", host):
    raise SystemExit("Use a lowercase DNS hostname")
if not any(ipaddress.IPv4Address(raw) in ipaddress.ip_network(n) for n in ["10.0.0.0/8","172.16.0.0/12","192.168.0.0/16"]):
    raise SystemExit("Use a private IPv4 address")
PY
test -d private && test ! -L private
mkdir private/lan
cd private/lan
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
openssl req -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -noenc -days 365 -sha256 \
 -subj "/CN=Waddleby LAN ($host)" -keyout "$tmp/ca.key" -out Waddleby-LAN.crt \
 -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' -addext 'keyUsage=critical,keyCertSign,cRLSign'
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -noenc -keyout tls.key -subj "/CN=$host" -out "$tmp/leaf.csr"
printf 'subjectAltName=DNS:%s,IP:%s\nbasicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\n' "$host" "$ip" >"$tmp/leaf.ext"
openssl x509 -req -in "$tmp/leaf.csr" -days 180 -sha256 -CA Waddleby-LAN.crt -CAkey "$tmp/ca.key" -extfile "$tmp/leaf.ext" -out tls.crt
openssl verify -CAfile Waddleby-LAN.crt -verify_hostname "$host" tls.crt
