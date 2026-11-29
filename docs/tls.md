# HTTPS

How-to. One task: serve the port of godepot over HTTPS. **HTTPS is optional.** On a network that nothing outside can reach, where there are no certificates for the internal addresses, plain HTTP works: tokens and passwords then cross that network in the clear, and `serve` logs a warning that says so.

## Settings

| Given | What the port speaks |
|---|---|
| `GODEPOT_TLS_CERT_FILE` and `GODEPOT_TLS_KEY_FILE` | HTTPS only: TLS 1.2 or newer, HTTP/1.1 |
| neither | plain HTTP |
| one of the two | nothing: the program does not start |

The certificate file is PEM, with the certificates of the authority chain after the server's own. The key file is PEM. godepot **checks no name** in the certificate: a self-signed one, or one for another address, is served as it is. Whether to trust it is the client's business.

The metrics port stays plain HTTP: keep it inside.

## With a self-signed certificate

```bash
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 365 -subj /CN=godepot -addext "subjectAltName=IP:127.0.0.1,DNS:localhost" -keyout tls.key -out tls.crt
```

(It prints nothing, or dots.) Put the name or address that your clients use in `subjectAltName`. Then, with the other settings of [configuration.md](configuration.md) given:

```bash
export GODEPOT_TLS_CERT_FILE=$PWD/tls.crt GODEPOT_TLS_KEY_FILE=$PWD/tls.key
godepot validate
```

```
settings: ok
tls: ok (the certificate ends 2027-11-28)
database: ok
settings of the database: ok (0 repositories, 0 rights)
seal key: not made yet (serve makes it)
store: ok
```

Run `godepot serve` and ask it (the port here is `GODEPOT_PORT=18443`):

```bash
curl -s --cacert tls.crt https://localhost:18443/readyz
```

```
{"checks":{"database":"ok"},"status":"ready"}
```

A client that does not know the certificate refuses it (`curl: (60) SSL certificate problem: self-signed certificate`), and one that speaks plain HTTP to the port gets `400` with `Client sent an HTTP request to an HTTPS server.`

Give `tls.crt` to the clients: `curl --cacert`; `SSL_CERT_FILE` for `crane` and other programs written in Go; the system's store of authorities for most of the rest.

## Renewing it

Replace the files. godepot looks at them at most once a second, when a connection comes, and takes a changed pair: no restart. The log says `the TLS certificate was read again`. A pair that cannot be used (half written, a key of another certificate) is not taken: the one in use stays, and the log says `the new TLS certificate or key cannot be used; the ones in use stay`.

A certificate that has ended is still served, with a warning at start. No metric says how long it has left: watch that from outside.

## In a container

The user of the image is 65532: it must be able to read both files. In Kubernetes, mount a Secret of type `kubernetes.io/tls`, set the two variables to `tls.crt` and `tls.key` of it, and give the probes `scheme: HTTPS`. **Not run** in Docker or Kubernetes.

## Behind a reverse proxy

A proxy that ends TLS and speaks plain HTTP to godepot works with neither setting. It has to send `X-Forwarded-Proto: https`, or the addresses of files in npm packuments begin with `http://`.

## Messages

| Message | Meaning | What to do |
|---|---|---|
| `GODEPOT_TLS_CERT_FILE and GODEPOT_TLS_KEY_FILE go together: ...` | only one is set | set both, or neither |
| `the TLS certificate and key (...): ...` | a file is missing or cannot be read, or the key is not the certificate's | the rest of the line says which |
| `serving plain HTTP: tokens and passwords cross the network in the clear ...` | no certificate is set | nothing, when that is meant |
| `the TLS certificate has ended: clients that check it will refuse it` | the date in it has passed | renew the files |
| `http: TLS handshake error from ...` | a client gave up or spoke something else | look at the client; often it does not trust the certificate |

## Checked

- 2026-11-29, the program against a real rqlite and blobgate with the certificate above: `validate`; the commands and answers of this page; TLS 1.1 refused; the metrics port in plain HTTP; a raw file of 200 MB written and read back; `crane copy` of `alpine:3.20` into an `oci` repository; the files replaced while it ran, the new certificate served and the old one no longer trusted.
- 2026-11-29, tests: `cmd/godepot/tls_test.go`.
- **Not run:** a certificate with an authority chain; Docker or Kubernetes; `docker`, `mvn`, `npm` or `pip` over HTTPS.
