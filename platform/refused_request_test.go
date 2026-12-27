package platform_test

import (
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"azugo.io/azugo"
	"azugo.io/azugo/server"
	"github.com/go-quicktest/qt"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/gmb-lib/go-platform-kit/config"
	"github.com/gmb-lib/go-platform-kit/platform"
)

// servedApp starts a server the way a service does, on a real socket, and
// answers its address and what it logs.
func servedApp(t *testing.T) (string, *observer.ObservedLogs) {
	t.Helper()

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	qt.Assert(t, qt.IsNil(err))

	address := probe.Addr().String()
	qt.Assert(t, qt.IsNil(probe.Close()))

	t.Setenv("SERVER_URLS", "http://"+address)
	t.Setenv("METRICS_ENABLED", "false")

	app, err := server.New(nil, server.Options{AppName: "document-svc", AppVer: "1.0.0"})
	qt.Assert(t, qt.IsNil(err))

	core, logs := observer.New(zapcore.DebugLevel)
	qt.Assert(t, qt.IsNil(app.ReplaceLogger(zap.New(core))))
	qt.Assert(t, qt.IsNil(platform.Setup(app, platform.Options{Config: config.New()})))

	app.Post("/cb", func(ctx *azugo.Context) {
		if _, err := ctx.Body.Bytes(); err != nil {
			ctx.Error(err)
		}
	})

	done := make(chan error, 1)

	go func() { done <- app.Start() }()

	t.Cleanup(func() {
		app.Stop()
		qt.Check(t, qt.IsNil(<-done))
	})

	for range 200 {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			qt.Assert(t, qt.IsNil(conn.Close()))

			return address, logs
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("the server did not start")

	return "", nil
}

// send writes the bytes as they are and reads until the server closes.
func send(t *testing.T, address, request string) {
	t.Helper()

	conn, err := net.Dial("tcp", address)
	qt.Assert(t, qt.IsNil(err))

	defer func() { qt.Check(t, qt.IsNil(conn.Close())) }()

	qt.Assert(t, qt.IsNil(conn.SetDeadline(time.Now().Add(5*time.Second))))

	_, err = conn.Write([]byte(request))
	qt.Assert(t, qt.IsNil(err))

	_, _ = io.Copy(io.Discard, conn)
}

const (
	refusedPath    = "/cb?q=secret-query&x=1"
	refusedHeaders = "Referer: https://app.example/?s=secret-referrer\r\n" +
		"Cookie: sid=secret-cookie\r\n" +
		"Authorization: Bearer secret-token\r\n"
	host = "Host: svc.example\r\n"
)

// A request the server refuses before the router is reported by the server
// itself, with the request's raw bytes in the error. The line keeps the reason
// and the two addresses, and none of the request.
func TestSetup_RefusedRequestIsNotLogged(t *testing.T) {
	address, logs := servedApp(t)

	line := func(method, path, proto string) string { return method + " " + path + " " + proto + "\r\n" }
	get := line("GET", refusedPath, "HTTP/1.1")

	for _, c := range []struct{ name, request, reason string }{
		{"a space in the target", line("GET", refusedPath+" two words", "HTTP/1.1") + host + refusedHeaders + "\r\n", "request"},
		{"a tab in the target", line("GET", refusedPath+"\ttab", "HTTP/1.1") + host + refusedHeaders + "\r\n", "invalid"},
		{"a method that is no token", line("G(T", refusedPath, "HTTP/1.1") + host + refusedHeaders + "\r\n", "unsupported http request method"},
		{"no method", "secret-query\r\n" + host + refusedHeaders + "\r\n", "cannot find http request method"},
		{"no protocol", "GET " + refusedPath + "\r\n" + host + refusedHeaders + "\r\n", "cannot find whitespace"},
		{"an unknown protocol", line("GET", refusedPath, "SPDY/9") + host + refusedHeaders + "\r\n", "unsupported http version"},
		{"an empty target", "GET  HTTP/1.1\r\n" + host + refusedHeaders + "\r\n", "request uri cannot be empty"},
		{"a header without a colon", get + host + refusedHeaders + "secret-line\r\n\r\n", "missing colon"},
		{"a space before a colon", get + host + refusedHeaders + "Cookie : secret-cookie\r\n\r\n", "invalid header key"},
		{"a control byte in a value", get + host + refusedHeaders + "X-Token: secret\x01token\r\n\r\n", "invalid header value"},
		{"no Host", get + refusedHeaders + "\r\n", "host header"},
		{"two Host headers", get + host + host + refusedHeaders + "\r\n", "host headers"},
		{"a bad Content-Length", get + host + refusedHeaders + "Content-Length: secret\r\n\r\n", "content-length"},
		{"an unknown transfer encoding", line("POST", refusedPath, "HTTP/1.1") + host + refusedHeaders +
			"Transfer-Encoding: secret-encoding\r\n\r\n", "transfer-encoding"},
		{"a long request", line("GET", refusedPath+strings.Repeat("a", 300)+" x", "HTTP/1.1") + host +
			"X-Pad: " + strings.Repeat("b", 300) + "\r\n" + refusedHeaders + "\r\n", "request"},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs.TakeAll()
			send(t, address, c.request)

			var entries []observer.LoggedEntry

			for range 200 {
				entries = append(entries, logs.TakeAll()...)
				if len(entries) > 0 {
					break
				}

				time.Sleep(10 * time.Millisecond)
			}

			var all strings.Builder
			for _, e := range entries {
				fmt.Fprintln(&all, e.Message, e.ContextMap())
			}

			got := all.String()

			qt.Check(t, qt.Not(qt.StringContains(got, "secret")))
			qt.Check(t, qt.StringContains(got, `error when serving connection "`+address+`"<->"127.0.0.1:`))
			qt.Check(t, qt.StringContains(got, "error when reading request headers: "))
			qt.Check(t, qt.StringContains(got, c.reason))
		})
	}
}
