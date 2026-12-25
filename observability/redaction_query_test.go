package observability

import (
	"errors"
	"fmt"
	"net/url"
	"testing"

	"azugo.io/azugo"
	"azugo.io/azugo/middleware"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// everything renders each entry's message and fields, so a value is found
// wherever it was written.
func everything(logs *observer.ObservedLogs) string {
	var out string

	for _, e := range logs.All() {
		out += e.Message + " " + fmt.Sprint(e.ContextMap()) + "\n"
	}

	return out
}

// The framework's request logger writes a request's query and referrer into the
// line's message and fields. Over a real request, no value of a sign-in's
// parameters reaches any of them.
func TestRedaction_QueryValuesInTheAccessLog(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)

	app := azugo.NewTestApp()
	app.UsePriority(middleware.RequestLogger)

	app.Get("/authorize", func(ctx *azugo.Context) {
		ctx.StatusCode(fasthttp.StatusSeeOther)
		ctx.Header.Set("Location", "https://idp.example/login?state=secret-location")
	})
	app.Start(t)

	defer app.Stop()

	// The test app sets its own logger when it starts.
	qt.Assert(t, qt.IsNil(app.ReplaceLogger(zap.New(core))))
	EnableRedaction(app.App, nil)

	next := url.QueryEscape("/authorize?client_id=web&state=secret-next")
	tc := app.TestClient()
	resp, err := tc.Get("/authorize?client_id=web&state=secret-state'secret-after-a-quote&Code=secret-code&tick%65t=secret-ticket"+
		"&code_challenge=secret-challenge&code_challenge_method=S256&next="+next,
		tc.WithHeader("Referer", "https://auth.example/authorize?nonce=secret-referrer&lang=lv"))
	qt.Assert(t, qt.IsNil(err))

	defer fasthttp.ReleaseResponse(resp)

	all := everything(logs)
	qt.Check(t, qt.Not(qt.StringContains(all, "secret-")))

	lines := logs.FilterFieldKey("url.query").All()
	qt.Assert(t, qt.HasLen(lines, 1))

	const query = "client_id=web&state=[REDACTED]&Code=[REDACTED]&tick%65t=[REDACTED]" +
		"&code_challenge=[REDACTED]&code_challenge_method=S256&next=[REDACTED]"

	fields := lines[0].ContextMap()
	qt.Check(t, qt.Equals(fields["url.query"].(string), query))
	qt.Check(t, qt.StringContains(fields["url.full"].(string), "/authorize?"+query))
	qt.Check(t, qt.Equals(fields["http.request.referer"].(string),
		"https://auth.example/authorize?nonce=[REDACTED]&lang=lv"))
	qt.Check(t, qt.StringContains(lines[0].Message, `"GET /authorize?`+query+` HTTP/1.1"`))
	qt.Check(t, qt.StringContains(lines[0].Message, `"https://auth.example/authorize?nonce=[REDACTED]&lang=lv"`))
}

// The same rule holds for a line the service writes itself: in its message, in
// an error and in a field baked into the logger.
func TestRedaction_QueryValuesInOtherLines(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	log := zap.New(&redactCore{Core: core, policy: DefaultRedactionPolicy()})

	address, err := url.Parse("https://idp.example/token?code=secret-stringer")
	qt.Assert(t, qt.IsNil(err))

	log.With(zap.String("next", "/authorize?state=secret-with")).Warn(
		"could not reach https://idp.example/a?code=secret-message",
		zap.Error(errors.New(`Get "https://idp.example/a?access_token=secret-error": timeout`)),
		zap.ByteString("raw", []byte("/x?login_hint=secret-bytes")),
		zap.Stringer("address", address),
		zap.String("url.fragment", "id_token=secret-fragment"),
	)

	all := everything(logs)
	qt.Check(t, qt.Not(qt.StringContains(all, "secret-")))
	qt.Check(t, qt.StringContains(all, "code=[REDACTED]"))
}

// Text with no such parameter is written as it came.
func TestRedaction_QueryValuesLeavesTheRest(t *testing.T) {
	p := DefaultRedactionPolicy()

	for _, s := range []string{
		"",
		"session state=open, code=7",
		"/documents?page=2&sort=name",
		"/logout?client_id=web&redirect_uri=https%3A%2F%2Fapp.example%2F&login_method=card",
		"/authorize?state=&code_challenge_method=S256",
		"/x?bad=%zz",
	} {
		qt.Check(t, qt.Equals(p.maskQuery(s), s))
	}
}
