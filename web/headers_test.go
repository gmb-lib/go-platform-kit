package web_test

import (
	"errors"
	"testing"

	"azugo.io/azugo"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"

	"github.com/gmb-lib/go-platform-kit/config"
	"github.com/gmb-lib/go-platform-kit/platform"
	"github.com/gmb-lib/go-platform-kit/web"
)

var protective = map[string]string{
	"X-Content-Type-Options": "nosniff",
	"Referrer-Policy":        "strict-origin-when-cross-origin",
	"X-Frame-Options":        "DENY",
}

// headerApp is a service booted by Setup with the headers taken through take,
// and a middleware registered ahead of them by Use that on demand refuses a
// request, as a rate limit does, or renders an error after the handler.
func headerApp(t *testing.T, take func(app *azugo.App)) *azugo.TestApp {
	t.Helper()

	app := azugo.NewTestApp()
	app.AppName = "portal-bff"
	qt.Assert(t, qt.IsNil(platform.Setup(app.App, platform.Options{Config: config.New(), PublicErrors: true})))

	app.Use(func(next azugo.RequestHandler) azugo.RequestHandler {
		return func(ctx *azugo.Context) {
			if ctx.Header.Get("X-Refuse") != "" {
				ctx.Error(errors.New("refused"))

				return
			}

			next(ctx)

			if ctx.Header.Get("X-Fail-After") != "" {
				ctx.Error(errors.New("failed afterwards"))
			}
		}
	})

	if take != nil {
		take(app.App)
	}

	app.Get("/ok", func(ctx *azugo.Context) { ctx.Text("fine") })
	app.Get("/error", func(ctx *azugo.Context) { ctx.Error(errors.New("broke")) })
	app.Get("/gone", func(ctx *azugo.Context) { ctx.NotFound() })
	app.Get("/panic", func(*azugo.Context) { panic("broke") })
	app.Get("/redirect", func(ctx *azugo.Context) { ctx.Redirect("/ok") })
	app.Get("/stricter-panic", func(ctx *azugo.Context) {
		ctx.Header.SetAlways("Referrer-Policy", "no-referrer")
		panic("broke")
	})
	app.Get("/twice", func(ctx *azugo.Context) {
		ctx.Header.Add("Referrer-Policy", "no-referrer")
		ctx.Header.Add("Referrer-Policy", "same-origin")
	})

	for name := range protective {
		app.Get("/set/"+name, func(ctx *azugo.Context) { ctx.Header.Set(name, "own") })
		app.Get("/add/"+name, func(ctx *azugo.Context) { ctx.Header.Add(name, "own") })
		app.Get("/always/"+name, func(ctx *azugo.Context) {
			ctx.Header.SetAlways(name, "own")
			ctx.Error(errors.New("broke"))
		})
		app.Get("/set-panic/"+name, func(ctx *azugo.Context) {
			ctx.Header.Set(name, "own")
			panic("broke")
		})
	}

	app.Start(t)
	t.Cleanup(app.Stop)

	return app
}

func values(resp *fasthttp.Response, name string) []string {
	var out []string

	for _, v := range resp.Header.PeekAll(name) {
		out = append(out, string(v))
	}

	return out
}

func get(t *testing.T, app *azugo.TestApp, path string, header ...string) *fasthttp.Response {
	t.Helper()

	tc := app.TestClient()

	var (
		resp *fasthttp.Response
		err  error
	)

	if len(header) == 2 {
		resp, err = tc.Get(path, tc.WithHeader(header[0], header[1]))
	} else {
		resp, err = tc.Get(path)
	}

	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(func() { fasthttp.ReleaseResponse(resp) })

	return resp
}

func checkProtective(t *testing.T, resp *fasthttp.Response) {
	t.Helper()

	for name, value := range protective {
		qt.Check(t, qt.DeepEquals(values(resp, name), []string{value}), qt.Commentf("%s", name))
	}

	qt.Check(t, qt.HasLen(values(resp, "Strict-Transport-Security"), 0))
	qt.Check(t, qt.HasLen(values(resp, "Content-Security-Policy"), 0))
}

type answer struct {
	name, method, path string
	status             int
}

var answers = []answer{
	{"a handler's answer", "GET", "/ok", 200},
	{"an error", "GET", "/error", 500},
	{"a handler's not found", "GET", "/gone", 404},
	{"a panic", "GET", "/panic", 500},
	{"a handler's redirect", "GET", "/redirect", 302},
	{"a trailing slash redirect", "GET", "/ok/", 301},
	{"a path case redirect", "GET", "/OK", 301},
	{"no such route", "GET", "/nothing", 404},
	{"method not allowed", "DELETE", "/ok", 405},
	{"options", "OPTIONS", "/ok", 204},
}

func TestSecurityHeaders_OnEveryAnswer(t *testing.T) {
	for name, take := range map[string]func(*azugo.App){
		"taken with Use":         func(app *azugo.App) { app.Use(web.SecurityHeaders) },
		"taken with UsePriority": func(app *azugo.App) { app.UsePriority(web.SecurityHeaders) },
	} {
		t.Run(name, func(t *testing.T) {
			app := headerApp(t, take)

			for _, a := range answers {
				t.Run(a.name, func(t *testing.T) {
					tc := app.TestClient()

					var (
						resp *fasthttp.Response
						err  error
					)

					switch a.method {
					case "GET":
						resp, err = tc.Get(a.path)
					case "DELETE":
						resp, err = tc.Delete(a.path)
					case "OPTIONS":
						resp, err = tc.Options(a.path)
					}

					qt.Assert(t, qt.IsNil(err))

					defer fasthttp.ReleaseResponse(resp)

					qt.Check(t, qt.Equals(resp.StatusCode(), a.status))
					checkProtective(t, resp)
				})
			}
		})
	}
}

// A refusal by a middleware registered ahead with Use never reaches a later
// one, so only the priority chain covers it.
func TestSecurityHeaders_PriorityCoversAnEarlierRefusal(t *testing.T) {
	app := headerApp(t, func(app *azugo.App) { app.UsePriority(web.SecurityHeaders) })

	resp := get(t, app, "/ok", "X-Refuse", "yes")
	qt.Check(t, qt.Equals(resp.StatusCode(), fasthttp.StatusInternalServerError))
	checkProtective(t, resp)
}

// A header the handler sets is left as it is, alone, and the other two are
// still added.
func TestSecurityHeaders_HandlersOwnValueStands(t *testing.T) {
	app := headerApp(t, func(app *azugo.App) { app.Use(web.SecurityHeaders) })

	for own := range protective {
		for _, how := range []string{"set", "add", "always"} {
			t.Run(how+" "+own, func(t *testing.T) {
				resp := get(t, app, "/"+how+"/"+own)

				for name, value := range protective {
					if name == own {
						value = "own"
					}

					qt.Check(t, qt.DeepEquals(values(resp, name), []string{value}), qt.Commentf("%s", name))
				}
			})
		}

		// The value set before a panic, or before an error rendered further
		// out, is on the answer that replaces the handler's.
		for name, path := range map[string]string{
			"set then panic ":              "/set-panic/",
			"set then failed further out ": "/set/",
		} {
			t.Run(name+own, func(t *testing.T) {
				resp := get(t, app, path+own, "X-Fail-After", "yes")
				qt.Check(t, qt.Equals(resp.StatusCode(), fasthttp.StatusInternalServerError))
				qt.Check(t, qt.DeepEquals(values(resp, own), []string{"own"}))

				for name, value := range protective {
					if name != own {
						qt.Check(t, qt.DeepEquals(values(resp, name), []string{value}), qt.Commentf("%s", name))
					}
				}
			})
		}
	}
}

// A stricter value than the default is never traded for it, and no value of a
// header set more than once is lost.
func TestSecurityHeaders_KeepsWhatIsThere(t *testing.T) {
	app := headerApp(t, func(app *azugo.App) { app.Use(web.SecurityHeaders) })

	resp := get(t, app, "/stricter-panic")
	qt.Check(t, qt.Equals(resp.StatusCode(), fasthttp.StatusInternalServerError))
	qt.Check(t, qt.DeepEquals(values(resp, "Referrer-Policy"), []string{"no-referrer"}))

	resp = get(t, app, "/twice")
	qt.Check(t, qt.DeepEquals(values(resp, "Referrer-Policy"), []string{"no-referrer", "same-origin"}))

	// Rendering an error joins the values of a repeated field into one.
	resp = get(t, app, "/twice", "X-Fail-After", "yes")
	qt.Check(t, qt.DeepEquals(values(resp, "Referrer-Policy"), []string{"no-referrer, same-origin"}))
}

// The headers are taken by a service, never installed for it.
func TestSecurityHeaders_NotInstalledBySetup(t *testing.T) {
	app := headerApp(t, nil)

	for _, path := range []string{"/ok", "/error", "/nothing"} {
		resp := get(t, app, path)

		for name := range protective {
			qt.Check(t, qt.HasLen(values(resp, name), 0), qt.Commentf("%s on %s", name, path))
		}
	}
}
