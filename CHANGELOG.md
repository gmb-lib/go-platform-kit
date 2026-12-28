# Changelog

Notable changes to this library, newest first. Versions are git tags; this file is written
for whoever bumps the dependency.

## v1.20.0

### Changed

- **The start waits for secret files that are not there yet.** Every file named by a `<NAME>_FILE` variable of the
  environment has to exist and hold something before the configuration is read; the wait is 30 seconds at most,
  `SECRET_FILE_WAIT` changes it and `0` turns it off. Until now a service that was started a moment before the agent
  that writes its secrets read them as not set, ended, and ran only at the next try, so the first deploy of a new
  version was reported as failed. The variables waited for are named on standard error, without path or value.
- **What stays:** a file that never comes is read as not set and the service's own validation decides, only half a
  minute later. A deploy that only looks whether the container runs therefore learns of a missing secret later. The
  framework's `health` command, which container health checks run, never waits.
- **What is not waited for:** a secret's file that a configuration file names, and not a variable.
- **What to do:** call `BaseConfiguration.Bind` first in your own `Bind`, before you read a secret (the documented
  order). A service that names a file it can do without says so: `config.New(config.WithoutWaitFor("SOME_FILE"))`,
  otherwise every start without that file takes the half minute. `SSL_CERT_FILE` is not waited for, nor is a file whose
  value is given directly as well. A test that names a missing file on purpose sets `SECRET_FILE_WAIT` to `0`.

### Added

- `config.WithoutWaitFor` and `config.Option`; `config.New` takes options. `BaseConfiguration.SecretFileWait`.

## v1.19.0

### Security: a refused request is no longer written into the log

- **What stood in the log, credentials included.** A request the server refuses before it is routed (a space or a
  tab in its target, a header without a colon, a missing or a second `Host`, a bad `Content-Length` and the like) was
  reported by the server itself in one line holding the request's raw bytes: its query, its referrer, its `Cookie`
  and its `Authorization` header, unmasked. No handler and no route had to exist for it.
- **Which line changes.** `error when serving connection "…"<->"…": error when reading request headers: …`. Every
  quoted text after that last part, the `contents: …` included, is now `[REDACTED]`; the two addresses, the reason
  and the buffer size stay. The same is done for the errors of reading response headers and trailers, wherever
  such an error is logged: in a message, an error field or a wrapped error.
- **What to do:** logs already written still hold it. Look for `error when reading request headers` and
  `contents:`, remove those lines or restrict who reads them, and treat tokens and cookies found there as exposed.
  A service gets the cut through `platform.Setup` (or `observability.EnableRedaction`); no code change is needed.

### Changed

- **The query of a request is no longer in the request log.** For every service that boots through `platform.Setup`,
  the access line and its `url.full` carry the path alone, and there is no `url.query` or `url.fragment` field. The
  referrer keeps its origin and path and loses its query and fragment. A redirect, a 404 and a 405 are logged the
  same way. Handlers read the query and the `Referer` header as before, a redirect's `Location` keeps the query,
  and traces are unchanged.
- **What to do:** a dashboard, alert or search that reads a query or a referrer's query from the request log finds
  nothing. A middleware of your own that cleared the query for the log can be removed. Call `platform.Setup` after
  `server.New` and before registering routes: a route registered earlier still logs its query. Anything that runs
  after the handler (a stream writer, a hijack handler, a goroutine kept by it) reads the query before the handler
  returns.
- After a panic the `OnFailure` hook sees an empty query and a referrer without its query and fragment.
- Every other log line keeps its query handling: the values of sign-in parameters are masked by name, so an address your own
  code logs still keeps the rest of its query.

### Added

- **`web.SecurityHeaders`**, a middleware a public-facing service takes itself
  (`app.UsePriority(web.SecurityHeaders)`, before registering routes): `X-Content-Type-Options: nosniff`,
  `Referrer-Policy: strict-origin-when-cross-origin` and `X-Frame-Options: DENY` on every answer. A value the handler
  set stays, after a panic or a later error too. `Setup` does not install it. It sends no `Strict-Transport-Security`; set that on the proxy that ends TLS.

## v1.18.0

### Changed

- **The caller's address is no longer in the traces.** A server span carries no `client.address`,
  `network.peer.address` or `network.peer.port`, for every route of a service that boots through `platform.Setup`.
  The request log keeps `source.ip`. A dashboard or query that reads one of the three from a trace finds nothing.
  A service that passes its own `opentelemetry.TracerProvider` in `TracingOptions` gets the framework's spans
  unchanged.

## v1.17.0

### Changed

- **`broker/natsbroker`: a failed message now waits before it is delivered again.** The wait is 1 s after the first
  failure and doubles with each delivery of that message, up to 5 minutes; it was redelivered at once, without end.
  There is still no maximum number of deliveries unless `ConsumerConfig.MaxDeliver` sets one. Order between messages is
  not kept while one is waiting, and waiting messages count towards the server's `MaxAckPending`.
- **A message that is not a valid envelope is terminated, not redelivered**, and logged once as an error with its
  subject, stream sequence and reason, never its content.
- **Log lines no longer hold the values of sign-in query parameters.** `state`, `code`, `nonce`, `code_challenge`,
  `ticket`, `login_hint`, the token parameters and the rest of the new `RedactionPolicy.QueryParams` are written as
  `[REDACTED]` wherever a message or a text field holds an address, the access log's line, `url.query`, `url.full`
  and referrer included; a parameter value that is an address carrying one of them is masked whole. Such addresses
  are followed three deep, and past that a value that still holds parameters is masked whole. It applies to every
  service on `platform.Setup`, and to a parameter of the same name that means something else. A service that builds
  its own `RedactionPolicy` instead of adding to the default has to list them.
- **A DPoP nonce challenge is logged at debug level** (`dpop nonce challenge`) instead of as a `request error`
  warning, when the answer carries `DPoP-Nonce` and `error="use_dpop_nonce"` at the time it is rendered: set both
  with `ctx.Header.SetAlways` before `ctx.Error`. Code that sets them after `ctx.Error` logs as before, which
  includes the authentication middleware of go-authbyte v0.55.0. The `OnFailure` hook is called as before.
- The error `broker.Dispatch` returns for such a message no longer quotes the decoder's text. Code that matched that
  text should use `errors.Is(err, broker.ErrInvalidEvent)`.

### Added

- `broker.ErrInvalidEvent`.
- `observability.RedactionPolicy.QueryParams`.
- `natsbroker.ConsumerConfig.FirstRetryDelay` and `MaxRetryDelay`.

## v1.16.1

### Fixed

- **A problem with a client-error status is no longer titled "Internal server error"** when its code has no title of its
  own: 402, 405 to 408, 411, 412, 414, 416, 417, 421, 423 to 426, 428, 431 and 451 now carry their status's name (for
  example "Precondition failed" and "Precondition required"). A code's own title and `WithTitle` still win, and status and
  code are unchanged. Server errors without a title stay "Internal server error". Nothing to do, unless a test expects
  the old title.

## v1.16.0

**Brings Azugo v0.53.** No source change in the kit: every exported symbol, signature and behaviour of its own is as in
v1.15.0.

### Changed

- **Azugo v0.53.0, Azugo Core v0.52.2 and OpenTelemetry for Azugo v0.53.0**, with the remaining dependency graph
  refreshed (`valkey-go` v1.0.81, `golang.org/x/crypto` v0.62.0). A service that takes this version inherits them:
  - **A proxy listed by address stays trusted** after the real-address middleware: `ctx.IsTrustedProxy()` judges the
    connection's peer, no longer the client address taken from the headers, so with `REVERSE_PROXY_TRUSTED_IPS` as an
    address list `IsTLS()`, `Host()` and the forwarded prefix now work (they were ignored). Code that rewrites the remote
    address uses `ctx.SetRemoteAddr`, which keeps the peer.
  - **`ctx.JSON` writes into a pooled buffer** that is taken back once the response is written: do not keep
    `ctx.Response().Body()` past that; copy what must outlive the request.
  - **`ctx.Accepts` and `ctx.AcceptsExplicit` honour `q` weights:** the most specific range decides, and one with `q=0`
    is refused.
  - **New:** `ctx.SetTraceContext`, `ctx.TraceID()` and `ctx.SpanID()`.
  - OpenTelemetry for Azugo's `nethttp.Transport` now returns an `http.RoundTripper`, no longer an
    `*otelhttp.Transport`.

### Missed in v1.15.0's notes

- v1.15.0 brought otelhttp v0.73.0: the span of an outgoing call through the kit's client is named by the method alone
  (`GET`, was `HTTP GET`), and the client's request body-size metric and `url.scheme` metric attribute are recorded only
  when switched on (`OTEL_GO_X_HTTP_METRICS_OPTIN`, `OTEL_GO_X_HTTP_METRIC_ATTRIBUTES_OPTIN`).

## v1.15.0

**Requires Go 1.27.5** (was 1.27.4) **and brings Azugo v0.52.** No source change in the kit: every exported symbol,
signature and behaviour of its own is as in v1.14.0.

### Changed

- **Azugo v0.52.1, Azugo Core v0.52.1, OpenTelemetry for Azugo v0.52.0 and fasthttp v1.83.0**, with the remaining
  dependency graph refreshed (OpenTelemetry v1.48.0, otelhttp v0.73.0, `nats.go` v1.56.0, `golang.org/x/net` v0.65.0,
  `golang.org/x/crypto` v0.61.0, gRPC v1.86.0). A service that takes this version inherits Azugo v0.52, so read what it
  changes for the service:
  - **Cookies are secure by default.** Every `ctx.Cookie.Set` and `Clear` without the new `azugo.CookieInsecure()`
    gets HttpOnly, SameSite=Lax (unless an option sets it), an empty Domain, and, when the request is TLS or the app is
    not in development, Secure and a `__Host-` (root path) or `__Secure-` (scoped path) name prefix; HttpOnly, Domain,
    Path and Secure cannot be loosened by an option. A cookie a browser script must read (an anti-forgery token, say)
    needs `CookieInsecure()`, or stays unread. `azugo.CookieDefaultSecurity()` is removed, so the build stops where it is
    called. `ctx.Cookie.Get` reads exactly the name `Set` writes and no longer falls back to another prefix variant.
  - **A request context after its request ends:** `Value()` and `Deadline()` answer nothing, and `Err()` stays
    `context.Canceled` once `Done()` has closed (the panic `context: internal error: missing cancel error` is gone). Work
    that outlives the handler on a detached request context (`context.WithoutCancel(ctx)`) no longer reads its trace
    span, correlation id or user from it.
  - **Forwarded headers are read from the right:** only the values of the `REVERSE_PROXY_LIMIT` nearest proxies
    (default 1) count, and `REVERSE_PROXY_LIMIT=0` now means none. A trusted proxy's `X-Forwarded-Prefix` goes before
    the base path in `BasePath()`, `BaseURL()`, redirects and default cookie paths.
  - **New:** `ctx.IsSameOrigin()`, `ctx.IsCrossOrigin()` and `middleware.CrossOriginProtection`.
  - **Core:** the `http_client` configuration section now applies to the app's own HTTP client, a named client's
    `base_url` is validated, and an error answer's body is read only up to 1 MiB.
  - **fasthttp v1.83.0** (Azugo itself is built on v1.81.0) is a security release: received request trailers are no
    longer read as headers, a form body is parsed only under the exact `application/x-www-form-urlencoded` media type,
    secure error messages carry no request data, and an HTTPS-to-HTTP redirect drops credentials.

## v1.14.0

### Fixed

- **No cache span carries the cache key any more.** Since OpenTelemetry for Azugo v0.50.0 (taken in v1.13.0), every
  cache span the framework records carries the attribute `azugo.cache.key` with the whole key: for a session store
  that is a session id, a one-time sign-in code or a refresh-token hash, written into the trace store. `EnableTracing`
  (and so `platform.Setup`) now registers its own cache recorder ahead of the framework's. It records the same spans,
  with the same names, the backend and instance attributes, the peer name and the failure status, and the same
  `azugo.cache.gets` and `azugo.cache.hits` counts, but never the key. The in-memory cache still records no span. A
  service's span name formatter still names the cache spans. Nothing to change in a service: bump and rebuild.
  A recorder a service passes through `TracingOptions`, whether named for the cache's get, get-hit, set and delete
  operations or a catch-all with no operations named, no longer runs for them: the kit answers every one of them,
  outside a recorded request too. A span name formatter is still asked, and must not return the key (it is given it).
  A failed operation's span still carries the error's text, as before; the cache's own errors name no key, but a
  service's loader error or a stored value that fails to decode can put text from the service into it. Azugo Core's
  per-instance `cache.SensitiveKeys()` option is still available and unaffected; it also covers the cache loader's
  event, which nothing here traces.
- **No rate-limit span is named after its key any more.** The framework names each rate-limit span
  `<OPERATION> <key>`, and a limiter's key is a client's address or a person's subject. `EnableTracing` now records
  the allow, peek, wait and reset operations itself: the span is named by the operation alone (`ALLOW`, `PEEK`,
  `WAIT`, `RESET`), or by a service's span name formatter, with the same `ratelimit.allowed`,
  `ratelimit.remaining` and `ratelimit.retry_after_ms` attributes and failure status. A recorder a service passes for
  these operations, or a catch-all one, no longer runs for them.

## v1.13.0

**Requires Go 1.27.4** (was 1.27.3) **and brings Azugo v0.50.** No source change in this library: every exported symbol, signature and behaviour is as in v1.12.0.

### Changed

- **Azugo v0.50.2, Azugo Core v0.50.1, OpenTelemetry v0.50.0 and fasthttp v1.79.0**, with the remaining dependency graph refreshed. A service that takes this version inherits Azugo v0.50, so read what it changes for the service: `ctx.Body.Bytes()`, `ctx.Form.Values()`, `StringOptional()`, `FileOptional()` and `Files()` now return `(value, error)` and stop the build until the error is handled (answer it with `ctx.Error(err)`); the framework now holds a request body to a limit (the route's `ctx.SetMaxBodySize`, else `SERVER_MAX_REQUEST_BODY_SIZE`, else 4 MiB) and answers 413 over it, so a route that takes larger uploads must set its own; a form or multipart body is read only when a handler asks for it; a gzip multipart body is now held to the limit after unpacking (v0.50.2). `golang.org/x/crypto` moves to v0.59.0.

## v1.12.0

### Added

- **An error can name the fields of the request at fault, as data.** A client that sent a request
  with a field empty or wrong used to learn only the error's title; the sentence naming the field
  is `detail`, which is internal by default and which RFC 9457 §3.1.4 tells clients not to parse.
  `Problem` and `PublicProblem` now carry `errors`, a list of `{"field": 15, "reason": "required"}`
  (RFC 9457 §3.2 extension members; a client that does not know it ignores it). Set it with
  `errors.WithFieldErrors(errors.FieldError{Field: 15, Reason: "required"})`. A field error is a
  field number and a short stable word and nothing else. `Relay` keeps it on the internal
  envelope. A service that only relays errors needs no code change to carry it.
- **The public edge forwards only reason words it knows.** A downstream's reason words travel on
  the internal envelope as long as they are well formed, but the public projection
  (`Problem.Public()`, which `PublicErrors` renders) forwards a list only when **every** word in it
  is known, so a word that names something inside a service never reaches a client; otherwise the
  whole list stays internal and the error's log line carries `error.field_errors_dropped`.
  `required` is built in. **To forward any other word, call
  `errors.RegisterFieldReason("too_long")` once at start-up in the service that renders the
  public envelope**, never from a package's `init` (the set is process-wide, like the one
  `RegisterReason` keeps); it panics on a word that is not a short stable word. A public edge that
  only ever relays `required` needs no change beyond taking this version. The check is
  `Problem.Public()`'s: a `PublicProblem` you build by hand is a plain data shape, checked for
  shape when written and never against the known words, as its `Detail` is not checked at all.

### Fixed

- **The renderer no longer writes into the `Problem` it is given.** It filled the service id and
  the trace id into the caller's own value, so a `Problem` kept in a variable and returned for many
  requests raced on that write, and every later response carried the trace id of the first request
  that rendered it. It now renders a copy. Update to take the fix; no code change is needed.
- **The list is checked by its own type, whoever writes or reads it.** The list is an
  `errors.FieldErrors`, and its JSON methods enforce the rules: at most 50 entries, each field from
  1 to 2147483647, each reason matching `^[a-z][a-z0-9_]{0,31}$`, no entry repeated. A list that
  breaks a rule, set by hand or decoded from a downstream body, is never trimmed or partly kept: it
  is written as `null` (`Problem.Public()` leaves the member out) and read as no list, and the rest
  of the error is kept. `encoding/json`, the web framework's own encoder, `ParseProblem` and the
  renderer all go through the same type, so a service that hands a `Problem` to `ctx.JSON` is held
  to the rule too. The renderer notes a dropped list on the error's one log line as
  `error.field_errors_dropped`; a path that does not log (`MarshalError`, `Public()` on its own)
  drops it silently. `Problem` and `PublicProblem` get no JSON method of their own, so a type that
  embeds either still writes and reads its other fields as before. One source-level exception: a
  type that embeds a `Problem` next to another embedded struct that also has an `Errors` field now
  has an ambiguous `Errors` selector, which stops it compiling, and loses that member on the wire;
  give the type a field of its own to resolve it. An invalid list is written as a literal
  `"errors":null` on the internal envelope, which a client that expects a list or nothing should
  tolerate; `Problem.Public()` leaves the member out instead.
- **A downstream's own `errors` member in another shape is dropped.** `ParseProblem` and a direct
  decode into a `Problem` now read `errors` as this list only. A body that sends something else
  under that name (RFC 9457's own validation example uses `detail` and `pointer`) is read as no
  list, never as a decode failure, and `ParseProblem` notes the drop on the log line.

## v1.11.6

### Fixed

- **The correlation id and the app instance id are now the request's own copies.** The correlation
  middleware kept both ids as read off the request header, a view over the server's request
  buffer, which is reused for the next request on the connection. Whatever kept an id past its
  request (the request's span when tracing exports it after the handler, an audit record queued
  for later delivery, a call a service makes in the background) could then carry another
  request's id or garbled bytes. The middleware now binds copies. Update to take the fix; no code
  change is needed.

## v1.11.5

Dependency maintenance. The module now requires Go 1.27.3 (was 1.27.2); CI follows the version
in `go.mod`.

- Updated Azugo to v0.40.2, Azugo Core and OpenTelemetry to v0.40.1, NATS to v1.55.0, and
  fasthttp to v1.77.0, with their dependency graph refreshed.

## v1.11.4

A security and dependency release with two things to act on: **this library now needs Go 1.27.2**,
and it **requires azugo v0.40.0**, which your service inherits when it takes this version.

### Changed

- **The module declares `go 1.27.2`** (was `1.27.0`). Go 1.27.2 fixes standard-library
  vulnerabilities that this library's code reaches under 1.27.0. `govulncheck` found nine it calls
  before the move and none after it: GO-2026-6603, -6605, -6607, -6608, -6610, -6611, -6612, -6613
  and -6617, in `net/http`, `crypto/tls`, `net/textproto` and `mime/multipart`, five of them also
  through `golang.org/x/net`. Raise your own module's `go` directive to `1.27.2`; from there the go
  command downloads and uses that toolchain by itself. CI that reads `go-version-file: go.mod`
  follows with no workflow edit.

- **`azugo.io/azugo`, `azugo.io/core` and `azugo.io/opentelemetry` move to v0.40.0** (were v0.38.1).
  Nothing in this library's API changed with them, but a service that takes this version runs on
  azugo v0.40.0 too. These are the azugo changes a service may notice:
  - **Outbound calls stop at the request deadline.** `httpclient.Outbound` has always inherited the
    inbound request's deadline; azugo now enforces that deadline on the call itself, where before a
    slow upstream ran to completion and the deadline error was reported afterwards.
  - **Cookies are found by their bare name.** With azugo's default cookie security, `Cookie.Get`,
    `All` and `Keys` resolve a `__Host-` or `__Secure-` cookie by the name it was set under, and
    `Clear` removes every prefixed variant the request carries.
  - **A redirect after a non-GET request answers `303 See Other`** instead of `302 Found`, unless a
    redirect status was already set.
  - **The cache interface gained `Add`, `Swap`, `Expire`, `TTL` and `Sync`.** A type of your own that
    implements it, a test fake included, needs those methods before it compiles.
  - **The application creates one more cache at start**, for the new server-side flash helper, and
    reads a new `flash` configuration section.
  - **Strings in trace spans and log records are copied** out of reused request buffers, so an
    attribute can no longer show another request's bytes. An unknown HTTP method is recorded as
    `_OTHER`. A new setting, `OTEL_EXPORTER_OTLP_MAX_RESPONSE_SIZE`, bounds the exporter's response.

### Notes

- **Other dependencies moved:** `nats.go` → **v1.54.0**, `fasthttp` → **v1.75.0**, OpenTelemetry →
  **v1.47.0**, with its log modules from v0.22.0 to **v1.47.0** now that the log API is stable,
  gRPC → **v1.84.0** and `golang.org/x/net` → **v0.61.0**. None changes this library's behaviour.

- **SKILL.md** now points to azugo's own documentation, documents `web.PathParam` (a route
  parameter decoded once) and says how a built-in reason renders through `FromResultCode`. CI's
  pinned GitHub Actions moved to their current commits.

- **CI's linter moved to golangci-lint v2.14.0** (was v2.13.1). The earlier release cannot read Go 1.27.2's
  compiled standard library and stops before linting anything. No code changed with it.

- The gate is green on Go 1.27.2: `go mod verify`, `go mod tidy -diff`, build, vet, `gofmt`,
  golangci-lint v2.14.0, and `go test -race` across all ten packages with **0 races**;
  `govulncheck` reports nothing this library calls.

## v1.11.3

Dependency maintenance with one thing to act on: **this library now needs Go 1.27**. No source
changed here and nothing it does behaves differently.

### Changed

- **The module declares `go 1.27.0`** (was `1.26.6`), so your own module has to be on Go 1.27
  before it can build against this one. A dependency's `go` line does **not** make the go command
  fetch a newer toolchain for you — measured both ways: a consumer whose own `go` directive is
  lower stops with a `requires go >= 1.27.0 (running go 1.26.6)` error, and it stops there with
  `GOTOOLCHAIN` on its `auto` default just as it does under `local`. Raise your own `go` directive
  to `1.27.0` first; from there the go command downloads and uses the 1.27 toolchain by itself, so
  nobody has to install Go by hand. CI that reads `go-version-file: go.mod` follows the bump with
  no workflow edit — a workflow naming a Go version in the YAML needs that line changed.

### Notes

- **Two indirect dependencies moved, neither of them called from here.**
  `github.com/molecule-man/go-brrr` → **v1.1.0** — the brotli implementation fasthttp has pulled in
  since v1.74.0; the release reworks encoder internals and hash tables, and nothing in this library
  compresses anything. The `google.golang.org/genproto/googleapis/{api,rpc}` snapshots move to
  **20260911204522**, through gRPC and OpenTelemetry. Relevant only if you audit dependencies or
  keep a bill of materials.

- The gate is green on the new set: `go mod verify`, `go mod tidy -diff`, build, vet, `gofmt`, and
  `go test -race` across all ten packages with **0 races**; `govulncheck` reports nothing this
  library calls.

## v1.11.2

Dependency maintenance: no source change in this library, and nothing here asks for a code change
in yours. One upstream behaviour change is worth knowing before you deploy — see *Changed*.

### Changed

- **The framework and HTTP stack moved up.** `azugo.io/azugo`, `azugo.io/core` and
  `azugo.io/opentelemetry` → **v0.38.1**, `github.com/valyala/fasthttp` → **v1.74.0**,
  `github.com/go-playground/validator/v10` → **v10.30.4**. No source change was needed here: the
  full gate is green on the new set — build, vet, `gofmt`, `go mod tidy -diff`, and `go test -race`
  across all ten packages with **0 races**.

- **The metrics endpoint no longer negotiates OpenMetrics.** This one is visible to your
  monitoring, not to your code. Up to and including azugo v0.38.0 a scraper sending
  `Accept: application/openmetrics-text` was answered with
  `Content-Type: application/openmetrics-text; version=1.0.0; charset=utf-8` and the `# EOF`
  terminator that format requires. From azugo **v0.38.1** the endpoint always answers
  `Content-Type: text/plain; version=0.0.4; charset=utf-8` and writes no `# EOF`. **The metric
  names, labels and values are unchanged** — only the content type and that trailing line.

  It reaches you on bump with nothing to opt into, because this library binds azugo's metrics
  configuration for every service that uses it. Prometheus, and anything else that accepts the
  plain-text exposition format, keeps working untouched. **Check your scrape configuration before
  you deploy** if it demands the OpenMetrics content type, or if it relies on `# EOF` to tell a
  complete scrape from a truncated one. This was not a new capability being withdrawn after one
  release: it was present in every azugo release from v0.32.0 onward.

### Notes

- **One module leaves the dependency graph and another joins it**, both transitively through
  fasthttp: `github.com/andybalholm/brotli` is gone, and `github.com/molecule-man/go-brrr` v1.0.1
  provides the brotli implementation in its place. Nothing in this library calls brotli directly,
  so this matters only if you audit dependencies or keep a bill of materials. Also moved
  indirectly: `klauspost/compress` → v1.20.0, and `golang.org/x/crypto` → v0.57.0, `x/net` →
  v0.59.0, `x/sys` → v0.48.0, `x/text` → v0.42.0.

- The wider fasthttp v1.74.0 release changes a great many files upstream. What is written above is
  what was read and measured against *this* library — not a review of that release.

## v1.11.1

Repository housekeeping only. No library code changed, so a bump from v1.11.0 asks nothing of you.
*(Written after the fact — the tag went out without an entry.)*

### Notes

- The repository gained a code of conduct, and the advisory DCO workflow was removed now that the
  sign-off is enforced by the organisation's app together with a branch ruleset. What a
  contribution has to carry is unchanged.

## v1.11.0

Additive: existing code compiles and behaves unchanged. What changes is that one call which
used to crash now works.

### Fixed

- **`broker.Stamp(nil, ev)` no longer panics.** It stamps the event and strips token-shaped
  attribute keys as always, and simply leaves the correlation and trace ids empty — there is no
  request to take them from. `correlation.FromContext(nil)` and `correlation.ID(nil)` return
  their zero values for the same reason.

  A nil request is not a mistake: background work — a scheduled sweep, a retention purge, an
  outbox drainer — has no request, and that is an ordinary state. Until now it was a nil-pointer
  dereference, so a background caller had no safe way to stamp an event at all and instead wrote
  the fields by hand. That mattered more than the crash: **the stripping is the security-relevant
  half of `Stamp`**, and a hand-rolled stamp is exactly where it gets left out.

  ```go
  // background work — no request to inherit correlation from
  ev := &broker.Envelope{EventType: "document.retention_swept", Outcome: broker.OutcomeSuccess}
  broker.Stamp(nil, ev)          // id + time + token stripping; correlation stays empty
  _ = pub.PublishStamped(ctx, topic, ev)
  ```

  Nothing on the request path changes: with a real request every field is filled exactly as
  before. If your code guarded against this by never calling `Stamp` off a request, that guard is
  now unnecessary but harmless.

## v1.10.0

Additive: existing code compiles unchanged. One behaviour arrives on bump without any opt-in,
listed under *Changed*.

### Added

- **A size cap for a JetStream stream.** `natsbroker.StreamConfig` gains `MaxBytes int64`
  (0 = unlimited, unchanged from today's behaviour), so a sink whose durable record lives
  somewhere else — its database — can bound the stream that is only its replay buffer. An
  unbounded stream otherwise grows until it fills the node it runs on.

  ```go
  _ = conn.EnsureStream(ctx, natsbroker.StreamConfig{
      Name: "AUDIT", Subjects: []string{"audit.>"}, Duplicates: 2 * time.Minute,
      MaxBytes: 128 << 20, // at the cap the OLDEST messages are discarded
  })
  ```

  Size it from the replay window you want, not from a guess at total volume: measure the bytes
  your events actually take and multiply. Leave it 0 where the stream itself is the record.

### Changed

- **`EnsureStream` now sets the discard policy explicitly to old-first.** At the cap the oldest
  messages are dropped and publishing keeps succeeding; the alternative — refusing the newest
  events once the stream is full — is the failure mode a bounded copy of an audit trail must not
  have. This matches what an unconfigured stream already did, so nothing changes for a stream
  without a cap.

- **The framework and telemetry dependencies move a minor: `azugo.io/azugo`, `azugo.io/core` and
  `azugo.io/opentelemetry` → v0.38.x, OpenTelemetry → v1.46.0 (contrib v0.71.0), gRPC → v1.83.2.**
  Nothing in this library's own surface changes with them — build, vet, tests, linter and
  `go mod tidy -diff` all pass unchanged. Two things in the framework are worth knowing before you
  bump, since you use it directly too:

  - `user.Basic`'s `MarshalJSON` **moved to a pointer receiver**. A `Basic` *value* therefore no
    longer satisfies `json.Marshaler`, so marshalling one by value silently produces default field
    JSON instead of the custom form. Marshal `*Basic`. (Nothing in this library or in any service
    we build uses that type — checked — but the failure is silent, not a compile error, which is
    why it is called out.)
  - `azugo.io/core` gains a **`password` package** (argon2id hashing with rehash detection). New
    capability, nothing removed.

- **`EnsureStream` was already create-*or-update*, and this is now stated and tested:** a limit
  added to a stream that already exists takes effect at the sink's next start, without deleting
  the stream. Verified against a real server, including that the cap holds, that the oldest
  messages are the ones discarded, and that the newest survive.

## v1.9.0

Additive: existing code compiles unchanged. Three behaviours do arrive on bump without any
opt-in, listed under *Changed*.

### Added

- **App instance id propagation.** A caller may send `X-App-Instance-Id` to identify the
  installation of the calling application. Where the correlation id answers "which request
  chain", this answers "which installation" — so one installation's calls stay findable
  across services and over time, which a per-request id cannot do.

  ```go
  iid := correlation.AppInstanceID(ctx)           // "" when the caller sent none
  iid = propagation.AppInstanceID(someContext)    // from a hop that only has a context
  ctx = propagation.WithAppInstanceID(ctx, iid)   // seed background work
  ```

  New symbols: `correlation.HeaderAppInstanceID`, `correlation.AppInstanceID`,
  `correlation.LogKeyAppInstanceID`, `propagation.HeaderAppInstanceID`,
  `propagation.WithAppInstanceID`, `propagation.AppInstanceID`,
  `propagation.AppInstanceRequestValueName`.

  Three properties worth knowing before you use it:

  - **Never minted locally.** An absent or invalid header simply means no value. It is
    validated exactly like the correlation id (bounded length, safe charset —
    `correlation.ValidID`), and an invalid inbound value is dropped rather than passed on.
  - **Telemetry, not identity.** Opaque, client-supplied and unauthenticated: any caller can
    send anything, and a well-formed value proves nothing about the sender. It must never be
    an input to an authorization, quota, or trust decision, and it is not a device
    attestation.
  - **Never a metric or log *label*.** It is unbounded per installation, so as a Prometheus
    label it multiplies every series by the number of installations. It belongs in the log
    body, as a span attribute, and in a table column — which is where this library puts it.

- **`errors.FailureHook` and `errors.FailureEvent`**, wired through the new
  `platform.Options.OnFailure`. A service that must keep its own record of the errors it
  returns sets one hook; this library calls it and stores nothing itself, so the service keeps
  its own store and taxonomy.

  ```go
  platform.Setup(a.App, platform.Options{
      Config:    a.config.BaseConfiguration,
      OnFailure: func(ctx *azugo.Context, evt errors.FailureEvent) { audit.Queue(evt) },
  })
  ```

  It fires **only for errors this service originates** — a problem relayed from downstream
  keeps its original `source`, so one downstream failure is audited once, where it happened,
  not once per hop that passes it on. `FailureEvent` is self-contained (`Service`, `Endpoint`,
  `Method`, `Code`, `ErrorMessage`, `StatusCode`, `AppInstanceID`, `CorrelationID`, `TraceID`,
  `OccurredAt`), so a hook can hand the struct to a worker and never touch the request.

  The hook contract, all of it a consequence of *where* it runs:

  - It is **synchronous, before the response is written**, so its latency is added to every
    error response. Hand the event to a bounded queue; dropping on a full queue beats delaying
    an error response. The most common cause of the 5xx you most want recorded is the
    database — write inline and the audit write is slow or down exactly when the service is
    already failing, on the same exhausted pool.
  - The `*azugo.Context` **must not outlive the call**: it is pooled and released when the
    request completes. Never retain it or hand it to a goroutine — copy from `FailureEvent`.
  - It **must not panic** and should swallow its own errors. A panicking hook is recovered and
    logged, but that guard exists because this code runs inside the framework's own panic
    recovery, where a second panic would take the process down. It is a backstop, not a
    contract to lean on.

  With `OnFailure` left nil the whole path is inert.

- **`httpclient.SetCorrelationHeaders(ctx, *fasthttp.RequestHeader)`** — sets the correlation
  id and, when present, the app instance id directly on a raw request header. For a client
  that builds its own request rather than passing options, so both paths forward the same
  headers and cannot drift. A hop that forwards ids by hand and does not use this will drop
  the instance id, and the id then stops at that service.

- **`errors.Handler` accepts hooks variadically** — `Handler(source string, public bool,
  hooks ...FailureHook)`. Existing two-argument calls compile unchanged.

### Changed

Three deltas arrive on bump even with `OnFailure` nil and no caller sending the new header:

- **Every root span now carries a `correlation_id` attribute.** This fires on every request,
  in every service, and there is no opt-out short of not installing the correlation
  middleware. The framework's server-span builder does not capture request headers, so
  without this the id was visible only on whichever outbound call happened to carry it.
- **Log lines gain an `app_instance_id` field** when the inbound request carried a valid
  `X-App-Instance-Id`. With no caller sending it, nothing changes.
- **`httpclient.CorrelationOptions` may now return two options** instead of at most one. Both
  documented call shapes spread it variadically, so this is safe; code that indexes the slice
  or asserts its length is not.

Also:

- `errors.FailureEvent.OccurredAt` is **UTC** by construction, matching the convention the
  broker already applies to event timestamps.
- **`azugo.io/azugo`, `azugo.io/core` → v0.37.x, `azugo.io/opentelemetry` → v0.37.x.** This
  release of the framework fixes a context-lifecycle panic, which is why the bump rides along
  here. Transitively it also replaces the Redis client with a Valkey one; a service that
  addresses a TLS Redis endpoint should confirm it uses a `rediss://` URL.
- The `go` directive is **1.26.6** — a floor, not a pin. Your own toolchain is otherwise
  unaffected by it, and with the default `GOTOOLCHAIN=auto` an older toolchain upgrades itself.
- `README.md` and `SKILL.md` document the two features above; `SKILL.md`'s framework version
  line was stale by three minors and is now correct.

---

The entries below were reconstructed from git history rather than written at the time, so they
say what each tag contains, not why.

## v1.8.0

- `web.PathParam` — decodes a captured route parameter.
- `.gitattributes` for consistent line endings across platforms.

## v1.7.0

- CI: dependency management and testing workflows reworked; a dependency-review workflow for
  pull requests; release workflow checks and summaries.
- Go version and dependencies updated.

## v1.6.0

- Dependency and import updates.

## v1.5.0

- `errors`: `AllowBuiltinOverride` for reason registration, so a service can intentionally
  shadow a built-in reason.

## v1.4.0

- `errors.RegisterReason` — service-specific taxonomy reasons, with custom rendering.
- `platform.Options.TracingOptions` — forwards custom OpenTelemetry instrumentation options
  through `Setup`.
- `errors`: `toProblem` honours a `ResponseStatusCode` alongside `Coder`.
- Framework dependencies updated.

## v1.3.0

- `errors`: test coverage for error handling and status codes; README and SKILL documentation
  for the RFC 9457 envelope.

## v1.2.1

- `errors`: problem title handling and error logging improved.

## v1.2.0

- `errors`: the RFC 9457 `application/problem+json` envelope.
- Dependency updates.

## v1.1.0

- `broker`: `PublishStamped`.

## v1.0.0

First release under `github.com/gmb-lib/go-platform-kit`, carrying the append-only guard on
the broker event envelope. Earlier history lives under the module's previous import path.
