package platform_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"azugo.io/azugo"
	"azugo.io/azugo/middleware"
	"azugo.io/opentelemetry"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/gmb-lib/go-platform-kit/config"
	pkerrors "github.com/gmb-lib/go-platform-kit/errors"
	"github.com/gmb-lib/go-platform-kit/platform"
)

// The spans Setup exports for a served request, an answered one and a failed
// one, carry no caller's address. Read on the wire, as a collector gets them:
// attribute keys and text values stand in the message as they are.
func TestSetup_ExportedServerSpansCarryNoCallerAddress(t *testing.T) {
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

	app := azugo.NewTestApp()
	app.AppName = "document-svc"

	// As a real server has it: a request is traced only when it is logged.
	app.UsePriority(middleware.RequestLogger)

	cfg := config.New()
	cfg.Telemetry = &opentelemetry.Configuration{Endpoint: collector.URL}
	qt.Assert(t, qt.IsNil(platform.Setup(app.App, platform.Options{Config: cfg})))

	app.Get("/fine", func(ctx *azugo.Context) {
		ctx.StatusCode(fasthttp.StatusNoContent)
	})
	app.Get("/boom", func(ctx *azugo.Context) {
		ctx.Error(pkerrors.NewProblem("err:upstream:unavailable", pkerrors.WithStatus(fasthttp.StatusBadGateway)))
	})
	app.Start(t)

	defer app.Stop()

	tc := app.TestClient()
	for _, path := range []string{"/fine", "/boom"} {
		resp, err := tc.Get(path)
		qt.Assert(t, qt.IsNil(err))
		fasthttp.ReleaseResponse(resp)
	}

	provider, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider)
	qt.Assert(t, qt.IsTrue(ok))
	qt.Assert(t, qt.IsNil(provider.ForceFlush(context.Background())))

	mu.Lock()
	defer mu.Unlock()
	sent := traces.String()

	// Both spans arrived, with the request's other attributes.
	qt.Assert(t, qt.StringContains(sent, "/fine"))
	qt.Assert(t, qt.StringContains(sent, "/boom"))
	qt.Assert(t, qt.StringContains(sent, "url.path"))

	for _, key := range []string{"client.address", "network.peer.address", "network.peer.port"} {
		qt.Check(t, qt.IsFalse(bytes.Contains([]byte(sent), []byte(key))), qt.Commentf("%s was exported", key))
	}
}
