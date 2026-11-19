#!/bin/sh
# Creates a self-signed code-signing certificate in the login keychain so
# `make install` can sign mcp2cli with a stable identity.
#
# Why: macOS Keychain items remember which app may read them. An unsigned or
# ad-hoc signed binary is identified by its hash, which changes on every
# build, so every rebuild triggers a new "mcp2cli wants to use ... keychain"
# prompt. A binary signed with a fixed certificate is identified by that
# certificate instead: click "Always Allow" once and later builds keep access.
#
# The private key never leaves the login keychain. Run once per machine.
set -eu

NAME="${CODESIGN_IDENTITY:-mcp2cli local signing}"
KEYCHAIN="${HOME}/Library/Keychains/login.keychain-db"
OPENSSL=/usr/bin/openssl # LibreSSL: writes PKCS#12 files `security` can import

if [ "$(uname -s)" != Darwin ]; then
	echo "macOS only" >&2
	exit 1
fi

if security find-identity -v -p codesigning | grep -qF "\"${NAME}\""; then
	echo "Signing identity \"${NAME}\" already exists."
	exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
umask 077

cat >"$tmp/openssl.cnf" <<CNF
[req]
distinguished_name = dn
x509_extensions = ext
prompt = no
[dn]
CN = ${NAME}
[ext]
basicConstraints = critical, CA:false
keyUsage = critical, digitalSignature
extendedKeyUsage = critical, codeSigning
subjectKeyIdentifier = hash
CNF

"$OPENSSL" req -x509 -newkey rsa:3072 -nodes -days 3650 -sha256 \
	-config "$tmp/openssl.cnf" -keyout "$tmp/key.pem" -out "$tmp/cert.pem" 2>/dev/null

# Random throwaway password for the temporary PKCS#12 bundle. `security import`
# only takes it as an argument; it is useless once the bundle is deleted.
"$OPENSSL" rand -hex 24 >"$tmp/pass"
"$OPENSSL" pkcs12 -export -inkey "$tmp/key.pem" -in "$tmp/cert.pem" \
	-name "$NAME" -passout "file:$tmp/pass" -out "$tmp/id.p12"

# -T /usr/bin/codesign: only codesign may use the key without a prompt.
security import "$tmp/id.p12" -k "$KEYCHAIN" -f pkcs12 \
	-P "$(cat "$tmp/pass")" -T /usr/bin/codesign >/dev/null

echo "Trusting the certificate for code signing (macOS asks for your password)..."
security add-trusted-cert -r trustRoot -p codeSign -k "$KEYCHAIN" "$tmp/cert.pem"

security find-identity -v -p codesigning | grep -F "\"${NAME}\""
echo "Done. Now run: make install"
