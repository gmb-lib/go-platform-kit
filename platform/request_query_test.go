package platform_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"azugo.io/azugo"
	"azugo.io/azugo/middleware"
	"azugo.io/opentelemetry"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/gmb-lib/go-platform-kit/config"
	pkerrors "github.com/gmb-lib/go-platform-kit/errors"
	"github.com/gmb-lib/go-platform-kit/observability"
	"github.com/gmb-lib/go-platform-kit/platform"
)

// queryApp boots an app the way a server does, the framework's request logger
// first and Setup before any route, and answers what the handlers saw and every
// line that was logged.
type queryApp struct {
	*azugo.TestApp

	logs *observer.ObservedLogs
	mu   sync.Mutex
	seen map[string]string
}

func (a *queryApp) saw(key, value string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.seen[key] = strings.Clone(value)
}

func (a *queryApp) read(key string) string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.seen[key]
}

func newQueryApp(t *testing.T, cfg *config.BaseConfiguration, beforeSetup ...azugo.RequestHandlerFunc) *queryApp {
	t.Helper()

	app := &queryApp{TestApp: azugo.NewTestApp(), seen: map[string]string{}}
	app.AppName = "document-svc"
	app.UsePriority(middleware.RequestLogger)
	app.UsePriority(beforeSetup...)
	qt.Assert(t, qt.IsNil(platform.Setup(app.App, platform.Options{Config: cfg})))

	app.Get("/search", func(ctx *azugo.Context) {
		app.saw("query", ctx.Query.Raw())
		app.saw("referer", ctx.Referer())

		if q := ctx.Query.StringOptional("q"); q != nil {
			ctx.Text(*q)
		}
	})

	group := app.Group("/v1")
	group.Get("/tasks", func(ctx *azugo.Context) {
		app.saw("query", ctx.Query.Raw())
	})

	app.Get("/go", func(ctx *azugo.Context) {
		ctx.Redirect("/search?" + ctx.Query.Raw())
	})
	app.Get("/panic", func(*azugo.Context) {
		panic("handler broke")
	})
	app.Get("/warn", func(ctx *azugo.Context) {
		err := errors.New(`Get "https://idp.example/a?state=hidden-state&lang=lv": timeout`)
		ctx.Log().Warn("could not reach https://idp.example/a?code=hidden-code&lang=lv", zap.Error(err))
	})

	app.Start(t)
	t.Cleanup(app.Stop)

	// The test app sets its own logger when it starts, so the observed one and
	// the redaction Setup installs go on top of it.
	core, logs := observer.New(zapcore.DebugLevel)
	qt.Assert(t, qt.IsNil(app.ReplaceLogger(zap.New(core))))
	observability.EnableRedaction(app.App, nil)

	app.logs = logs

	return app
}

// everyLine renders every message and field, so a value is found wherever it
// was written.
func (a *queryApp) everyLine() string {
	var b strings.Builder

	for _, e := range a.logs.All() {
		fmt.Fprintln(&b, e.Message, e.ContextMap())
	}

	return b.String()
}

// requestLine is the one access line written since the last call.
func (a *queryApp) requestLine(t *testing.T) (string, map[string]any) {
	t.Helper()

	lines := a.logs.FilterField(zap.String("event.action", "http-request")).All()
	qt.Assert(t, qt.HasLen(lines, 1))

	a.logs.TakeAll()

	return lines[0].Message, lines[0].ContextMap()
}

const secretQuery = "q=secret+text&assignee=secret-member&fieldValue=secret%20value"

func TestSetup_RequestQueryIsNotLogged(t *testing.T) {
	app := newQueryApp(t, config.New())
	tc := app.TestClient()

	for _, c := range []struct {
		name, method, target string
		status               int
		line                 string
		location             string
	}{
		{name: "route", method: "GET", target: "/search", status: 200, line: "/search"},
		{name: "route of a group", method: "GET", target: "/v1/tasks", status: 200, line: "/v1/tasks"},
		{name: "handler's redirect", method: "GET", target: "/go", status: 302, line: "/go", location: "/search?" + secretQuery},
		{name: "trailing slash", method: "GET", target: "/search/", status: 301, line: "/search/", location: "/search?" + secretQuery},
		{name: "wrong case", method: "GET", target: "/SEARCH", status: 301, line: "/SEARCH", location: "/search?" + secretQuery},
		{name: "not found", method: "GET", target: "/nothing", status: 404, line: "/nothing"},
		{name: "method not allowed", method: "DELETE", target: "/search", status: 405, line: "/search"},
		{name: "options", method: "OPTIONS", target: "/search", status: 204, line: "/search"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var (
				resp *fasthttp.Response
				err  error
			)

			switch c.method {
			case "GET":
				resp, err = tc.Get(c.target + "?" + secretQuery)
			case "DELETE":
				resp, err = tc.Delete(c.target + "?" + secretQuery)
			case "OPTIONS":
				resp, err = tc.Options(c.target + "?" + secretQuery)
			}

			qt.Assert(t, qt.IsNil(err))

			defer fasthttp.ReleaseResponse(resp)

			qt.Check(t, qt.Equals(resp.StatusCode(), c.status))

			if c.location != "" {
				qt.Check(t, qt.StringContains(string(resp.Header.Peek("Location")), c.location))
			}

			qt.Check(t, qt.Not(qt.StringContains(app.everyLine(), "secret")))

			message, fields := app.requestLine(t)
			qt.Check(t, qt.StringContains(message, `"`+c.method+" "+c.line+` HTTP/1.1"`))
			qt.Check(t, qt.IsTrue(strings.HasSuffix(fields["url.full"].(string), c.line)), qt.Commentf("%s", fields["url.full"]))
			qt.Check(t, qt.Equals(fields["url.path"].(string), c.line))
			_, has := fields["url.query"]
			qt.Check(t, qt.IsFalse(has))
		})
	}
}

// The handler reads its query as ever.
func TestSetup_HandlerStillReadsItsQuery(t *testing.T) {
	app := newQueryApp(t, config.New())

	resp, err := app.TestClient().Get("/search?" + secretQuery)
	qt.Assert(t, qt.IsNil(err))

	defer fasthttp.ReleaseResponse(resp)

	qt.Check(t, qt.Equals(app.read("query"), secretQuery))
	qt.Check(t, qt.Equals(string(resp.Body()), "secret text"))
}

func TestSetup_RequestWithoutQueryIsLoggedAsBefore(t *testing.T) {
	app := newQueryApp(t, config.New())
	tc := app.TestClient()

	resp, err := tc.Get("/search", tc.WithHeader("Referer", "https://app.example/list"))
	qt.Assert(t, qt.IsNil(err))

	defer fasthttp.ReleaseResponse(resp)

	message, fields := app.requestLine(t)
	qt.Check(t, qt.StringContains(message, `"GET /search HTTP/1.1" 200 0 "https://app.example/list"`))
	qt.Check(t, qt.Equals(fields["http.request.referer"].(string), "https://app.example/list"))
	qt.Check(t, qt.IsTrue(strings.HasSuffix(fields["url.full"].(string), "/search")))
}

// A panic is answered outside the request logger, so it has no access line of
// the framework's own; a service that recovers one inside the logger does.
func TestSetup_PanickingRequestQueryIsNotLogged(t *testing.T) {
	t.Run("as the framework answers it", func(t *testing.T) {
		app := newQueryApp(t, config.New())

		resp, err := app.TestClient().Get("/panic?" + secretQuery)
		qt.Assert(t, qt.IsNil(err))

		defer fasthttp.ReleaseResponse(resp)

		qt.Check(t, qt.Equals(resp.StatusCode(), fasthttp.StatusInternalServerError))
		qt.Check(t, qt.StringContains(app.everyLine(), "handler broke"))
		qt.Check(t, qt.Not(qt.StringContains(app.everyLine(), "secret")))
	})

	t.Run("recovered inside the request logger", func(t *testing.T) {
		recovering := func(next azugo.RequestHandler) azugo.RequestHandler {
			return func(ctx *azugo.Context) {
				defer func() {
					if recover() != nil {
						ctx.StatusCode(fasthttp.StatusServiceUnavailable)
					}
				}()

				next(ctx)
			}
		}
		app := newQueryApp(t, config.New(), recovering)

		resp, err := app.TestClient().Get("/panic?" + secretQuery)
		qt.Assert(t, qt.IsNil(err))

		defer fasthttp.ReleaseResponse(resp)

		qt.Check(t, qt.Not(qt.StringContains(app.everyLine(), "secret")))

		message, _ := app.requestLine(t)
		qt.Check(t, qt.StringContains(message, `"GET /panic HTTP/1.1" 503`))
	})
}

// What follows a "#" in a request's target is not part of its path, and may
// hold a query. No browser sends it, so the request is handed over whole.
func TestSetup_RequestFragmentIsNotLogged(t *testing.T) {
	app := newQueryApp(t, config.New())

	req := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(req)

	req.Header.SetHost("svc.example")
	req.SetRequestURI("/search#secret-fragment?q=secret-after")

	var rctx fasthttp.RequestCtx

	rctx.Init(req, nil, nil)
	app.Handler(&rctx)

	qt.Check(t, qt.Not(qt.StringContains(app.everyLine(), "secret")))

	message, _ := app.requestLine(t)
	qt.Check(t, qt.StringContains(message, `"GET /search HTTP/1.1"`))
}

func TestSetup_RefererIsLoggedWithoutQueryAndFragment(t *testing.T) {
	app := newQueryApp(t, config.New())
	tc := app.TestClient()

	for _, c := range []struct{ sent, logged string }{
		{"https://app.example/list?q=secret-search", "https://app.example/list"},
		{"https://app.example/list#secret-fragment", "https://app.example/list"},
		{"https://app.example/list#secret-fragment?q=secret", "https://app.example/list"},
		{"https://app.example/a/b?next=%2Fx%3Fq%3Dsecret#secret", "https://app.example/a/b"},
		{"https://app.example/list?", "https://app.example/list"},
		{"https://app.example/", "https://app.example/"},
		{"/list?q=secret", "/list"},
		{"?q=secret", ""},
	} {
		// On a route and on an answer of the framework's own.
		for _, path := range []string{"/search", "/nothing"} {
			resp, err := tc.Get(path, tc.WithHeader("Referer", c.sent))
			qt.Assert(t, qt.IsNil(err))
			fasthttp.ReleaseResponse(resp)

			qt.Check(t, qt.Not(qt.StringContains(app.everyLine(), "secret")), qt.Commentf("%s", c.sent))

			message, fields := app.requestLine(t)

			logged, _ := fields["http.request.referer"].(string)
			qt.Check(t, qt.Equals(logged, c.logged), qt.Commentf("%s", c.sent))

			shown := c.logged
			if shown == "" {
				shown = "-"
			}

			qt.Check(t, qt.StringContains(message, ` "`+shown+`" `), qt.Commentf("%s", c.sent))
		}

		// The handler reads the header as it was sent.
		qt.Check(t, qt.Equals(app.read("referer"), c.sent))
	}
}

// The other lines keep masking by name: the address stays, the value goes.
func TestSetup_OtherLinesStillMaskByName(t *testing.T) {
	app := newQueryApp(t, config.New())

	resp, err := app.TestClient().Get("/warn")
	qt.Assert(t, qt.IsNil(err))

	defer fasthttp.ReleaseResponse(resp)

	all := app.everyLine()
	qt.Check(t, qt.Not(qt.StringContains(all, "hidden-")))
	qt.Check(t, qt.StringContains(all, "https://idp.example/a?code=[REDACTED]&lang=lv"))
	qt.Check(t, qt.StringContains(all, "https://idp.example/a?state=[REDACTED]&lang=lv"))
}

// The exported span is what it was: it names the path and never held the query.
func TestSetup_ServerSpanIsUnchangedByTheQueryCut(t *testing.T) {
	var (
		mu     sync.Mutex
		traces bytes.Buffer
	)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/v1/traces" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		traces.Write(body)
	}))
	t.Cleanup(collector.Close)

	cfg := config.New()
	cfg.Telemetry = &opentelemetry.Configuration{Endpoint: collector.URL}
	app := newQueryApp(t, cfg)

	resp, err := app.TestClient().Get("/search?" + secretQuery)
	qt.Assert(t, qt.IsNil(err))
	fasthttp.ReleaseResponse(resp)

	provider, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider)
	qt.Assert(t, qt.IsTrue(ok))
	qt.Assert(t, qt.IsNil(provider.ForceFlush(context.Background())))

	mu.Lock()
	defer mu.Unlock()
	sent := traces.String()

	for _, want := range []string{"GET /search", "url.path", "url.full", "http.response.status_code"} {
		qt.Check(t, qt.StringContains(sent, want))
	}

	qt.Check(t, qt.IsFalse(strings.Contains(sent, "secret")))
}

// After a panic the failure hook runs once the request has been cut.
func TestSetup_FailureHookAfterAPanicSeesTheCutRequest(t *testing.T) {
	app := azugo.NewTestApp()
	app.AppName = "document-svc"

	var query, referer []string

	hook := func(ctx *azugo.Context, _ pkerrors.FailureEvent) {
		query = append(query, strings.Clone(ctx.Query.Raw()))
		referer = append(referer, strings.Clone(ctx.Referer()))
	}
	qt.Assert(t, qt.IsNil(platform.Setup(app.App, platform.Options{Config: config.New(), OnFailure: hook})))
	app.Get("/error", func(ctx *azugo.Context) { ctx.Error(errors.New("broke")) })
	app.Get("/panic", func(*azugo.Context) { panic("broke") })
	app.Start(t)

	defer app.Stop()

	tc := app.TestClient()

	for _, path := range []string{"/error", "/panic"} {
		resp, err := tc.Get(path+"?q=text", tc.WithHeader("Referer", "https://app.example/list?q=text"))
		qt.Assert(t, qt.IsNil(err))
		fasthttp.ReleaseResponse(resp)
	}

	qt.Check(t, qt.DeepEquals(query, []string{"q=text", ""}))
	qt.Check(t, qt.DeepEquals(referer, []string{"https://app.example/list?q=text", "https://app.example/list"}))
}
