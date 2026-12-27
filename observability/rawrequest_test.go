package observability

import (
	"bufio"
	"fmt"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
	"github.com/pkg/errors"
	"github.com/valyala/fasthttp"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// The server's errors hold the bytes they could not read. However such an error
// is logged, the reason stays and the bytes go.
func TestRedaction_RawRequestInErrors(t *testing.T) {
	var header fasthttp.RequestHeader

	refused := header.Read(bufio.NewReader(strings.NewReader(
		"GET /cb?q=secret-query HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer secret-token\r\nsecret \"line\r\n\r\n")))
	qt.Assert(t, qt.IsNotNil(refused))
	qt.Assert(t, qt.StringContains(refused.Error(), "secret-token"))

	core, logs := observer.New(zapcore.DebugLevel)
	log := zap.New(&redactCore{Core: core, policy: DefaultRedactionPolicy()})

	log.With(zap.String("cause", refused.Error())).Warn("failed: "+refused.Error(),
		zap.Error(refused),
		zap.NamedError("wrapped", errors.Wrap(fmt.Errorf("read: %w", refused), "outer")),
		zap.NamedError("joined", multierr.Append(errors.New("first"), refused)),
		zap.ByteString("bytes", []byte(refused.Error())),
	)

	all := everything(logs)
	qt.Check(t, qt.Not(qt.StringContains(all, "secret")))
	qt.Check(t, qt.StringContains(all, "error when reading request headers: "))
	qt.Check(t, qt.StringContains(all, "missing colon"))
}

// A response the client of the server's library could not read is quoted the
// same way, its cookies with it.
func TestRedaction_RawResponseInErrors(t *testing.T) {
	var header fasthttp.ResponseHeader

	refused := header.Read(bufio.NewReader(strings.NewReader(
		"HTTP/1.1 200 OK\r\nSet-Cookie: sid=secret-cookie\r\nbroken secret\r\n\r\n")))
	qt.Assert(t, qt.IsNotNil(refused))
	qt.Assert(t, qt.StringContains(refused.Error(), "secret-cookie"))

	got := DefaultRedactionPolicy().maskText(`Get "https://idp.example/x": ` + refused.Error())

	qt.Check(t, qt.Not(qt.StringContains(got, "secret")))
	qt.Check(t, qt.StringContains(got, `Get "https://idp.example/x": error when reading response headers: `))
}

// Raw request text goes whatever a policy lists.
func TestRedaction_RawRequestNeedsNoQueryParams(t *testing.T) {
	p := &RedactionPolicy{}

	qt.Check(t, qt.Equals(
		p.maskText(`error when reading request headers: invalid header value "Bearer a\"b": buffer size=9, contents: "x"..."y"`),
		`error when reading request headers: invalid header value [REDACTED]: buffer size=9, contents: [REDACTED]...[REDACTED]`))
	// Cut off inside a quoted text: nothing of it is left.
	qt.Check(t, qt.Equals(
		p.maskText(`error when reading response trailer: invalid trailer value "Bearer`),
		`error when reading response trailer: invalid trailer value [REDACTED]`))
}

// Text that only looks alike holds nothing of a request and is kept.
func TestRedaction_LookAlikeTextIsKept(t *testing.T) {
	p := DefaultRedactionPolicy()

	for _, s := range []string{
		`error when serving connection "10.0.0.1:80"<->"10.0.0.2:5": i/o timeout`,
		`file contents: "three lines"`,
		`invalid header value "X-Api-Version"`,
		`unsupported http version "2" in "the manifest"`,
		`error when reading the headers of "report.csv"`,
		`Get "https://idp.example/x": error when reading response headers: EOF`,
		`fasthttp: unsupported http request method`,
	} {
		qt.Check(t, qt.Equals(p.maskText(s), s))
	}
}

// A part of a multipart body whose header cannot be read is quoted by the
// standard library, after words of its own.
func TestRedaction_RawPartHeaderInErrors(t *testing.T) {
	for _, part := range []string{
		"secret without a colon\r\n\r\nx",
		" secret begins with a space: y\r\n\r\nx",
		": secret without a name\r\n\r\nx",
	} {
		_, refused := multipart.NewReader(strings.NewReader("--b\r\n"+part+"\r\n--b--\r\n"), "b").NextPart()
		qt.Assert(t, qt.IsNotNil(refused), qt.Commentf("%q", part))
		qt.Assert(t, qt.StringContains(refused.Error(), "secret"), qt.Commentf("%q", part))

		got := DefaultRedactionPolicy().maskText("cannot read multipart/form-data body: " + refused.Error())

		qt.Check(t, qt.Not(qt.StringContains(got, "secret")), qt.Commentf("%q", part))
		qt.Check(t, qt.StringContains(got, "cannot read multipart/form-data body: malformed MIME header"), qt.Commentf("%q", part))
	}
}
