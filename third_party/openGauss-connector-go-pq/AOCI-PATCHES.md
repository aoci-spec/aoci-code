# AOCI connector patch set

This module is based on the official
`gitcode.com/opengauss/openGauss-connector-go-pq` v1.0.8 source release. AOCI
keeps the upstream module path and legacy `ParseConfig` behavior while applying
the following narrowly scoped production hardening:

- reserve process stdout for the host protocol and send the default connector
  logger to stderr;
- perform TLS query cancellation on the dedicated cancel socket without
  closing or upgrading the main connection, and when that CancelRequest
  cannot reach the server, end a read still blocked on the main connection
  with a deadline so the query honors its context;
- provide `ParseConfigStrict`, an opt-in deterministic configuration entrypoint
  that does not consume ambient libpq or home-directory configuration and does
  not permit TLS downgrade or multi-host fallback, rejects unknown parameters,
  requires an absolute explicit CA path when supplied, and enforces TLS 1.2 or
  later;
- keep dial, TLS negotiation, authentication, and startup reads within the
  caller's connection context; and
- reject truncated SHA256/SM3 authentication challenges and server-controlled
  PBKDF2 iteration counts outside `1..1,000,000` before parsing or computation;
  and
- refuse a backend message whose length is below its own header or above the
  server's 1 GiB allocation limit as a driver error, and read large frames
  incrementally instead of eagerly pre-allocating up to 1 GiB from a 5-byte
  header;
- convert `runtime.Error` wire-decoding panics in `errRecover` into driver
  errors on a bad connection rather than crashing the host process;
- bound the main socket deadline on query cancellation even when the cancel
  socket itself completes, and redact query-string, `opengauss://`, spaced, and
  escaped-quote password forms in `redactPW`/`redactURL`;
- refuse a connection string whose quoted value ends in a backslash instead of
  stepping past the end of the input, which panicked in every parser entry
  point (found by fuzzing `ParseConfigStrict`);
- validate backend column format codes (`formatText`/`formatBinary`) in
  `parsePortalRowDescribe`, replace `encode.go`'s `panic("not reached")` with
  `errorf`, and convert non-`error` panics in `conn.errRecover` into driver
  errors on a bad connection instead of crashing the host process;
- redact `*url.Error` messages, `sslpassword`, and unterminated quoted password
  values in `parseConfigError`/`redactPW`/`redactURL`;
- arm `watchCancel(ctx)` before `cn.begin(mode)` in `BeginTx` so transaction
  startup honors context cancellation, and clear `cn.txnFinish` in `closeTxn`;
- restrict URL scheme detection in `ParseConfigStrict` to RFC 3986 schemes so
  key=value passwords containing `://` are accepted without leaking secrets,
  redact `parseConfigError.msg`, `mogdb://`, `;`-delimited query parameters,
  and backslash-escaped DSN passwords, and drain TLS cancel sockets via `can.c`.

The upstream `LICENSE.md` remains authoritative for this vendored module.
