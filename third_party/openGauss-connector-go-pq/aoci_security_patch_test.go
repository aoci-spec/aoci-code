package pq

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseConfigStrictIgnoresAmbientConfiguration(t *testing.T) {
	ambient := map[string]string{
		"HOME":                 t.TempDir(),
		"PGHOST":               "ambient.invalid",
		"PGPORT":               "1",
		"PGDATABASE":           "ambient_database",
		"PGUSER":               "ambient_user",
		"PGPASSWORD":           "ambient_password",
		"PGPASSFILE":           filepath.Join(t.TempDir(), "ambient.pgpass"),
		"PGAPPNAME":            "ambient_application",
		"PGCONNECT_TIMEOUT":    "999",
		"PGSSLMODE":            "disable",
		"PGSSLKEY":             filepath.Join(t.TempDir(), "ambient.key"),
		"PGSSLCERT":            filepath.Join(t.TempDir(), "ambient.crt"),
		"PGSSLROOTCERT":        filepath.Join(t.TempDir(), "ambient-root.crt"),
		"PGTARGETSESSIONATTRS": "read-only",
		"PGSERVICE":            "ambient_service",
		"PGSERVICEFILE":        filepath.Join(t.TempDir(), "ambient-service.conf"),
		"PGLOGGERLEVEL":        "trace",
	}
	for name, value := range ambient {
		setenvForTest(t, name, value)
	}

	config, err := ParseConfigStrict("host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=verify-full")
	if err != nil {
		t.Fatalf("ParseConfigStrict returned an error: %v", err)
	}
	if config.Host != "db.example.test" || config.Port != 5432 || config.Database != "app" || config.User != "reader" || config.Password != "secret" {
		t.Fatalf("strict config used ambient connection settings: %#v", config)
	}
	if config.ConnectTimeout != 0 {
		t.Fatalf("strict config used ambient connect timeout: %v", config.ConnectTimeout)
	}
	if config.Logger != nil || config.LogLevel != 0 {
		t.Fatalf("strict config used ambient logger settings: logger=%T level=%v", config.Logger, config.LogLevel)
	}
	if got := config.RuntimeParams[paramApplicationName]; got != "" {
		t.Fatalf("strict config used ambient application name: %q", got)
	}
	if config.TLSConfig == nil || config.TLSConfig.InsecureSkipVerify || config.TLSConfig.ServerName != "db.example.test" {
		t.Fatalf("strict config did not preserve verify-full: %#v", config.TLSConfig)
	}
	if len(config.Fallbacks) != 0 {
		t.Fatalf("strict config created fallback connections: %#v", config.Fallbacks)
	}
}

func TestParseConfigStrictRequiresExplicitConnectionFields(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{"host", "port=5432 dbname=app user=reader password=secret sslmode=disable", "host must be explicitly provided"},
		{"port", "host=localhost dbname=app user=reader password=secret sslmode=disable", "port must be explicitly provided"},
		{"database", "host=localhost port=5432 user=reader password=secret sslmode=disable", "database must be explicitly provided"},
		{"user", "host=localhost port=5432 dbname=app password=secret sslmode=disable", "user must be explicitly provided"},
		{"password", "host=localhost port=5432 dbname=app user=reader sslmode=disable", "password must be explicitly provided"},
		{"sslmode", "host=localhost port=5432 dbname=app user=reader password=secret", "sslmode must be explicitly provided"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseConfigStrict(test.dsn)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseConfigStrict error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestParseConfigStrictRejectsAmbientFileAndLoggerFeatures(t *testing.T) {
	for _, parameter := range []string{
		paramService, paramServiceFile, paramPassFile, paramLoggerLevel,
		paramConnectTimeout, paramTargetSessionAttrs, paramKrbSrvName,
		paramClientEncoding, paramMinReadBufferSize, "search_path",
	} {
		t.Run(parameter, func(t *testing.T) {
			dsn := "host=localhost port=5432 dbname=app user=reader password=secret sslmode=disable " + parameter + "=forbidden"
			_, err := ParseConfigStrict(dsn)
			if err == nil || !strings.Contains(err.Error(), parameter+" is not permitted") {
				t.Fatalf("ParseConfigStrict error = %v, want forbidden %s", err, parameter)
			}
		})
	}
}

func TestParseConfigStrictTLSPolicy(t *testing.T) {
	tests := []struct {
		name    string
		dsn     string
		wantErr string
		wantTLS bool
	}{
		{"remote verify-full", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=verify-full", "", true},
		{"localhost disable", "host=localhost port=5432 dbname=app user=reader password=secret sslmode=disable", "numeric loopback", false},
		{"IPv4 loopback disable", "host=127.0.0.1 port=5432 dbname=app user=reader password=secret sslmode=disable", "", false},
		{"IPv6 loopback disable", "host=::1 port=5432 dbname=app user=reader password=secret sslmode=disable", "", false},
		{"Unix socket disable", "host=/tmp port=5432 dbname=app user=reader password=secret sslmode=disable", "", false},
		{"remote disable", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=disable", "numeric loopback", false},
		{"allow", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=allow", "not permitted", false},
		{"prefer", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=prefer", "not permitted", false},
		{"require", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=require", "not permitted", false},
		{"verify-ca", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=verify-ca", "not permitted", false},
		{"Unix socket verify-full", "host=/tmp port=5432 dbname=app user=reader password=secret sslmode=verify-full", "must use sslmode=disable", false},
		{"multiple hosts", "host=localhost,127.0.0.1 port=5432 dbname=app user=reader password=secret sslmode=disable", "multiple hosts", false},
		{"multiple ports", "host=localhost port=5432,5433 dbname=app user=reader password=secret sslmode=disable", "multiple hosts", false},
		{"MogDB URL", "mogdb://reader:secret@127.0.0.1:5432/app?sslmode=disable", "protocol mogdb", false},
		{"unknown URL", "https://reader:secret@127.0.0.1:5432/app?sslmode=disable", "protocol https", false},
		{"relative CA", "host=db.example.test port=5432 dbname=app user=reader password=secret sslmode=verify-full sslrootcert=relative-ca.pem", "absolute path", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config, err := ParseConfigStrict(test.dsn)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("ParseConfigStrict error = %v, want substring %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseConfigStrict returned an error: %v", err)
			}
			if got := config.TLSConfig != nil; got != test.wantTLS {
				t.Fatalf("TLSConfig presence = %v, want %v", got, test.wantTLS)
			}
			if config.TLSConfig != nil && config.TLSConfig.MinVersion != tls.VersionTLS12 {
				t.Fatalf("strict TLS minimum version = %d, want TLS 1.2", config.TLSConfig.MinVersion)
			}
			if len(config.Fallbacks) != 0 {
				t.Fatalf("strict config created fallback connections: %#v", config.Fallbacks)
			}
		})
	}
}

func TestConnectorContextBoundsTLSStartup(t *testing.T) {
	config, err := ParseConfigStrict("host=127.0.0.1 port=5432 dbname=app user=reader password=secret sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	connector, err := NewConnectorConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	connection, err := connector.Connect(ctx)
	if err == nil {
		if connection != nil {
			_ = connection.Close()
		}
		t.Fatal("TLS blackhole unexpectedly produced a connection")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("TLS blackhole error = %v, want context deadline", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("TLS blackhole ignored context for %v", elapsed)
	}
}

func TestNewPrintfLoggerWritesToStderr(t *testing.T) {
	logger, ok := NewPrintfLogger(LogLevelInfo).(*printfLogger)
	if !ok {
		t.Fatalf("NewPrintfLogger returned %T", logger)
	}
	if logger.l.Writer() != os.Stderr {
		t.Fatalf("NewPrintfLogger writer = %T, want os.Stderr", logger.l.Writer())
	}
}

func TestBadClientCertificateDoesNotWriteStdout(t *testing.T) {
	tempDir := t.TempDir()
	certBytes, err := os.ReadFile(filepath.Join("certs", "server.crt"))
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := os.ReadFile(filepath.Join("certs", "postgresql.key"))
	if err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(tempDir, "client.crt")
	keyPath := filepath.Join(tempDir, "client.key")
	if err := os.WriteFile(certPath, certBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyBytes, 0600); err != nil {
		t.Fatal(err)
	}

	output := captureStdout(t, func() {
		_, err = configTLSStrict(map[string]string{
			paramHost:    "db.example.test",
			paramSSLMode: "verify-full",
			paramSSLCert: certPath,
			paramSSLKey:  keyPath,
		})
	})
	if err == nil {
		t.Fatal("configTLSStrict accepted a mismatched client certificate and key")
	}
	if output != "" {
		t.Fatalf("configTLSStrict wrote to stdout: %q", output)
	}
}

func TestCancelTLSFailureUsesOnlyCancelConnection(t *testing.T) {
	mainConnection := &recordingConn{}
	cancelConnection := &recordingConn{writeErr: errors.New("cancel TLS write failed")}
	cn := &conn{
		c: mainConnection,
		config: &Config{
			DialFunc: func(context.Context, string, string) (net.Conn, error) {
				return cancelConnection, nil
			},
			minReadBufferSize: 8,
		},
		fallbackConfig: &FallbackConfig{
			Host:      "localhost",
			Port:      5432,
			TLSConfig: &tls.Config{},
		},
	}

	err := cn.cancel(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cancel TLS write failed") {
		t.Fatalf("cancel error = %v, want cancel TLS failure", err)
	}
	if mainConnection.writes != 0 || mainConnection.closed {
		t.Fatalf("cancel touched main connection: writes=%d closed=%v", mainConnection.writes, mainConnection.closed)
	}
	if cancelConnection.writes == 0 || !cancelConnection.closed {
		t.Fatalf("cancel connection was not used and closed: writes=%d closed=%v", cancelConnection.writes, cancelConnection.closed)
	}
}

func TestCancelContextBoundsTLSStartupAndServerEOF(t *testing.T) {
	for _, test := range []struct {
		name      string
		tlsConfig *tls.Config
		drain     bool
	}{
		{name: "TLS response stall", tlsConfig: &tls.Config{}},
		{name: "server EOF stall", drain: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, server := net.Pipe()
			if test.drain {
				go func() { _, _ = io.Copy(io.Discard, server) }()
			}
			t.Cleanup(func() { _ = server.Close() })
			cn := &conn{
				config: &Config{
					DialFunc:          func(context.Context, string, string) (net.Conn, error) { return client, nil },
					minReadBufferSize: 8,
				},
				fallbackConfig: &FallbackConfig{Host: "127.0.0.1", Port: 5432, TLSConfig: test.tlsConfig},
			}
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			started := time.Now()
			err := cn.cancel(ctx)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cancel stall error = %v, want context deadline", err)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("cancel stall ignored context for %v", elapsed)
			}
		})
	}
}

// Locks: a quoted DSN value ending in a backslash is refused by every parser
// entry point instead of panicking with a slice past the end of the input.
func TestParseConfigStrictRejectsTrailingBackslashInQuotedValue(t *testing.T) {
	for _, dsn := range []string{"='\\", "host='h\\", "host='h' password='p\\"} {
		for name, parse := range map[string]func(string) error{
			"ParseConfigStrict": func(s string) error { _, err := ParseConfigStrict(s); return err },
			"ParseConfig":       func(s string) error { _, err := ParseConfig(s); return err },
			"ParseURLToMap":     func(s string) error { _, err := ParseURLToMap(s); return err },
		} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s(%q) panicked: %v", name, dsn, r)
					}
				}()
				if err := parse(dsn); err == nil {
					t.Fatalf("%s(%q) accepted a value that ends in a backslash", name, dsn)
				}
			}()
		}
	}
}

func TestServerPBKDF2IterationBounds(t *testing.T) {
	for _, iterations := range []int{1, maxServerPBKDF2Iterations} {
		if err := validateServerPBKDF2Iterations(iterations); err != nil {
			t.Fatalf("validateServerPBKDF2Iterations(%d) = %v", iterations, err)
		}
	}
	for _, iterations := range []int{-1, 0, maxServerPBKDF2Iterations + 1} {
		if err := validateServerPBKDF2Iterations(iterations); err == nil {
			t.Fatalf("validateServerPBKDF2Iterations(%d) unexpectedly succeeded", iterations)
		}
	}
}

func TestAuthenticationPayloadAndIterationFailuresAreDriverErrors(t *testing.T) {
	tests := []struct {
		name    string
		payload []byte
		want    string
	}{
		{"short SHA256 method", authPayload(AuthReqSha256, nil), "invalid SHA256 authentication method payload"},
		{"short SHA256 challenge", authPayload(AuthReqSha256, int32Bytes(Sha256Password)), "invalid SHA256 authentication challenge payload"},
		{"zero SHA256 iterations", challengePayload(AuthReqSha256, Sha256Password, 0), "PBKDF2 iteration count 0"},
		{"excessive SHA256 iterations", challengePayload(AuthReqSha256, Sha256Password, maxServerPBKDF2Iterations+1), "outside the permitted range"},
		{"short SM3 method", authPayload(AuthReqSm3, nil), "invalid SM3 authentication method payload"},
		{"short SM3 challenge", authPayload(AuthReqSm3, int32Bytes(Sm3Password)), "invalid SM3 authentication challenge payload"},
		{"zero SM3 iterations", challengePayload(AuthReqSm3, Sm3Password, 0), "PBKDF2 iteration count 0"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cn := &conn{config: &Config{Password: "secret"}}
			buf := readBuf(test.payload)
			got := recoverAuthPanic(func() { cn.auth(&buf) })
			if got == nil {
				t.Fatal("auth unexpectedly succeeded")
			}
			if _, ok := got.(runtime.Error); ok {
				t.Fatalf("auth panicked with runtime error: %v", got)
			}
			err, ok := got.(error)
			if !ok || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("auth panic = %#v, want driver error containing %q", got, test.want)
			}
		})
	}
}

func authPayload(code int, payload []byte) []byte {
	result := int32Bytes(code)
	return append(result, payload...)
}

func challengePayload(code, method, iterations int) []byte {
	payload := int32Bytes(method)
	payload = append(payload, make([]byte, 64+8)...)
	payload = append(payload, int32Bytes(iterations)...)
	return authPayload(code, payload)
}

func int32Bytes(value int) []byte {
	result := make([]byte, 4)
	binary.BigEndian.PutUint32(result, uint32(value))
	return result
}

func recoverAuthPanic(fn func()) (recovered interface{}) {
	defer func() { recovered = recover() }()
	fn()
	return nil
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = writer
	defer func() { os.Stdout = original }()

	fn()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func setenvForTest(t *testing.T, name, value string) {
	t.Helper()
	original, present := os.LookupEnv(name)
	if err := os.Setenv(name, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv(name, original)
		} else {
			_ = os.Unsetenv(name)
		}
	})
}

type recordingConn struct {
	writes   int
	closed   bool
	writeErr error
}

func (c *recordingConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *recordingConn) Write(p []byte) (int, error)      { c.writes++; return len(p), c.writeErr }
func (c *recordingConn) Close() error                     { c.closed = true; return nil }
func (c *recordingConn) LocalAddr() net.Addr              { return dummyAddr("local") }
func (c *recordingConn) RemoteAddr() net.Addr             { return dummyAddr("remote") }
func (c *recordingConn) SetDeadline(time.Time) error      { return nil }
func (c *recordingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *recordingConn) SetWriteDeadline(time.Time) error { return nil }

type dummyAddr string

func (a dummyAddr) Network() string { return string(a) }
func (a dummyAddr) String() string  { return string(a) }

// A cancel that cannot reach the server still ends a read stuck on the main
// connection, so the query honors its context on a black-holed network.
func TestFailedCancelUnblocksMainConnectionRead(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	// The server never answers; draining it only lets Close send its
	// terminate message.
	go func() { _, _ = io.Copy(io.Discard, server) }()
	cn := &conn{
		c: client,
		config: &Config{
			DialFunc: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("cancel dial black-holed")
			},
			minReadBufferSize: 8,
		},
		fallbackConfig: &FallbackConfig{Host: "127.0.0.1", Port: 5432},
	}
	ctx, cancel := context.WithCancel(context.Background())
	finish := cn.watchCancel(ctx)
	defer finish()
	readDone := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(client, make([]byte, 1))
		readDone <- err
	}()
	cancel()
	select {
	case err := <-readDone:
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("stuck read ended with %v, want a deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a failed cancel left the main connection read blocked")
	}
}

// A backend frame whose length is below its own four bytes, or above the
// server's allocation limit, is a driver error, never a panic or an
// unbounded allocation.
func TestRecvMessageRejectsImpossibleLengths(t *testing.T) {
	for _, frame := range [][]byte{{'D', 0, 0, 0, 3}, {'D', 0, 0, 0, 0}, {'D', 0x7f, 0xff, 0xff, 0xff}} {
		cn := &conn{buf: bufio.NewReader(bytes.NewReader(frame)), scratch: make([]byte, 512)}
		var r readBuf
		if _, err := cn.recvMessage(&r); err == nil || !strings.Contains(err.Error(), "invalid backend message length") {
			t.Fatalf("frame %v: err=%v", frame, err)
		}
	}
}

func TestAOCIRedactPWCoversAllForms(t *testing.T) {
	cases := []struct {
		in     string
		secret string
	}{
		{"postgres://u@127.0.0.1:5432/db?password=QuerySecret123&sslmode=disable", "QuerySecret123"},
		{"opengauss://u:UrlSecret456@127.0.0.1:5432/db?sslmode=disable", "UrlSecret456"},
		{"host=127.0.0.1 password = SpacedSecret789 user=u", "SpacedSecret789"},
		{`host=127.0.0.1 password='esc\'QuoteSecret' user=u`, "QuoteSecret"},
		{`host=127.0.0.1 sslpassword='SSLSecret001' user=u`, "SSLSecret001"},
		{`host=127.0.0.1 password='UnterminatedSecret002`, "UnterminatedSecret002"},
		{"opengauss://u@127.0.0.1:5432/db?sslpassword=QuerySSLSecret003", "QuerySSLSecret003"},
		{"postgres://u:BrokenURLSecret004@127.0.0.1:badport/db", "BrokenURLSecret004"},
	}
	for _, tc := range cases {
		got := redactPW(tc.in)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("redactPW(%q) leaked secret %q: %q", tc.in, tc.secret, got)
		}
	}
	urlErr := &url.Error{Op: "parse", URL: "postgres://u:NestedURLErrSecret005@127.0.0.1:badport/db", Err: errors.New("invalid port")}
	cfgErr := &parseConfigError{connString: urlErr.URL, msg: "cannot parse URL", err: urlErr}
	if strings.Contains(cfgErr.Error(), "NestedURLErrSecret005") {
		t.Fatalf("parseConfigError leaked secret from *url.Error: %q", cfgErr.Error())
	}
}

func TestAOCIErrRecoverConvertsRuntimeError(t *testing.T) {
	cn := &conn{}
	var err error
	func() {
		defer cn.errRecover(&err)
		var b []byte
		_ = b[1]
	}()
	if err == nil || !strings.Contains(err.Error(), "protocol runtime error") {
		t.Fatalf("expected protocol runtime error, got %v", err)
	}
	if cn.err.get() != driver.ErrBadConn {
		t.Fatalf("expected connection marked bad, got %v", cn.err.get())
	}
}

func TestAOCIRecvMessageLargeTruncatedHeaderDoesNotOOM(t *testing.T) {
	// 5-byte header claiming 512 MiB followed immediately by EOF must fail
	// cleanly with io.ErrUnexpectedEOF without pre-allocating 512 MiB.
	frame := []byte{'D', 0x20, 0x00, 0x00, 0x04}
	cn := &conn{buf: bufio.NewReader(bytes.NewReader(frame)), scratch: make([]byte, 512)}
	var r readBuf
	_, err := cn.recvMessage(&r)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrUnexpectedEOF, got %v", err)
	}
}

type deadlineRecorderConn struct {
	net.Conn
	deadline time.Time
}

func (d *deadlineRecorderConn) SetDeadline(t time.Time) error {
	d.deadline = t
	return nil
}

func TestAOCIUnblockAfterCancelSetsGraceDeadlineOnNilError(t *testing.T) {
	rec := &deadlineRecorderConn{}
	cn := &conn{c: rec}
	before := time.Now()
	cn.unblockAfterFailedCancel(nil)
	if rec.deadline.IsZero() || rec.deadline.Before(before) || rec.deadline.After(before.Add(watchCancelDialContextTimeout+time.Second)) {
		t.Fatalf("expected bounded grace deadline, got %v (before=%v)", rec.deadline, before)
	}
}

func TestAOCIErrRecoverConvertsNonErrorPanicAndRejectsInvalidColumnFormat(t *testing.T) {
	cn := &conn{}
	var err error
	func() {
		defer cn.errRecover(&err)
		panic("not reached")
	}()
	if err == nil || !strings.Contains(err.Error(), "unexpected protocol error") {
		t.Fatalf("expected non-error panic converted to driver error, got %v", err)
	}
	if cn.err.get() != driver.ErrBadConn {
		t.Fatalf("expected connection marked bad, got %v", cn.err.get())
	}

	// Build a RowDescription frame with 1 column and an invalid format code (99).
	var buf bytes.Buffer
	buf.Write([]byte{0, 1})        // 1 column
	buf.WriteString("col\x00")     // name
	buf.Write(make([]byte, 6))     // tableOID + attrNum
	buf.Write([]byte{0, 0, 0, 25}) // OID text
	buf.Write([]byte{0xff, 0xff})  // len
	buf.Write([]byte{0, 0, 0, 0})  // mod
	buf.Write([]byte{0, 99})       // invalid format code 99
	rb := readBuf(buf.Bytes())

	cn2 := &conn{}
	var parseErr error
	func() {
		defer cn2.errRecover(&parseErr)
		_ = parsePortalRowDescribe(&rb)
	}()
	if parseErr == nil || !strings.Contains(parseErr.Error(), "unknown column format code 99") {
		t.Fatalf("expected unknown column format code error, got %v", parseErr)
	}
}

func TestAOCICloseTxnClearsTxnFinish(t *testing.T) {
	calls := 0
	cn := &conn{txnFinish: func() { calls++ }}
	cn.closeTxn()
	cn.closeTxn()
	if calls != 1 || cn.txnFinish != nil {
		t.Fatalf("closeTxn must invoke txnFinish once and clear it: calls=%d nil=%t", calls, cn.txnFinish == nil)
	}
}

func TestAOCIParseConfigStrictKeyValuePasswordWithSchemeDelimiterAndRedaction(t *testing.T) {
	dsn := "host=127.0.0.1 port=5432 dbname=app user=reader password='Secret://Password99' sslmode=disable"
	cfg, err := ParseConfigStrict(dsn)
	if err != nil {
		t.Fatalf("ParseConfigStrict rejected valid key=value password containing ://: %v", err)
	}
	if cfg.Password != "Secret://Password99" {
		t.Fatalf("Password=%q, want Secret://Password99", cfg.Password)
	}
	for _, tc := range []struct {
		in     string
		secret string
	}{
		{"mogdb://u:MogSecret123@127.0.0.1:5432/db?sslmode=disable", "MogSecret123"},
		{"postgresql://u@127.0.0.1:5432/db?sslmode=disable;password=SemiSecret456", "SemiSecret456"},
		{"host=127.0.0.1 password=Esc\\ SpaceSecret789 user=u", "Esc\\ SpaceSecret789"},
	} {
		got := redactPW(tc.in)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("redactPW(%q) leaked %q: %q", tc.in, tc.secret, got)
		}
	}
	msgErr := &parseConfigError{connString: "host=127.0.0.1", msg: "bad password=LeakedMsgSecret001"}
	if strings.Contains(msgErr.Error(), "LeakedMsgSecret001") {
		t.Fatalf("parseConfigError.Error() leaked secret from e.msg: %q", msgErr.Error())
	}
}
