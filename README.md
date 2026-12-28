# go-platform-kit

The thin, project-specific glue over [Azugo](https://azugo.io) that every backend service
imports so that **config, telemetry, errors, correlation, and broker access are wired
identically** across the fleet.

It does **not** replace Azugo's telemetry — it standardizes how every service turns it on
and adds the project glue Azugo cannot know about (the correlation model linking a trace
to the three audit regimes, PII/secret log redaction, and the frozen broker event
envelope). It re-implements none of Azugo's logger, metrics, or tracer.

See [`SKILL.md`](./SKILL.md) for usage conventions, and [`CHANGELOG.md`](./CHANGELOG.md) for what
each tag changes — read that before bumping the dependency.

**Scope (a v1 commitment):** this kit targets [Azugo](https://azugo.io) services. Its
entrypoints take `*azugo.App` / `*azugo.Context` by design, and it is version-pinned in
lockstep with `azugo.io/*`. It is not a general-purpose Go toolkit; non-Azugo stacks should
implement the (small, documented) envelope contract directly.

**Event envelope stability:** the `broker.Envelope` JSON schema is **append-only** —
new optional fields may be added; existing fields and attribute keys are never renamed
or removed. A schema test pins the struct's field set, so a rename or removal fails CI.
`Envelope.DataSubjects` values must be **pseudonymous internal identity references**,
never national identifiers, names, or e-mail addresses.

**Error envelope:** every service renders one RFC 9457 `application/problem+json` shape
(`errors.Problem`) with a stable machine `code` (`err:domain:reason`); the public boundary projects
it to a topology-free shape (`errors.PublicProblem`, dropping `source`/`chain`). It is
**append-only** in the same spirit as the event envelope. An error can name the fields of the
request at fault as data (`errors`, a list of `{field, reason}`: a number and a short word, nothing
free-text), which survives a relay, and the public projection when every reason word in it is one the edge
knows (`RegisterFieldReason`). See [`SKILL.md`](./SKILL.md) §4 for
the produce/relay/render API.

## Install

```sh
go get github.com/gmb-lib/go-platform-kit
```

Pinned in lockstep to `azugo.io/azugo`, `azugo.io/core`, and `azugo.io/opentelemetry`.

## One-call bootstrap

```go
func (a *App) init() error {
    if err := platform.Setup(a.App, platform.Options{
        Config: a.config.BaseConfiguration,
    }); err != nil {
        return err
    }
    // …service-specific wiring…
    return nil
}
```

After `Setup` the service has standardized logging + redaction, metrics, OpenTelemetry
tracing, and the correlation middleware installed, and the query of a request kept out of the request log.

## Packages

| Package | Owns |
|---|---|
| `platform` | `Setup(app, Options)` — the single bootstrap entrypoint (incl. `TracingOptions` for custom instrumentation and `OnFailure` for the error-audit hook) |
| `config` | `BaseConfiguration` + the standard fleet env, and the wait for secret files that are still to be written |
| `observability` | log redaction, metric naming, OpenTelemetry enablement (incl. bespoke HTTP-client tracing, cache tracing that never records a cache key, and server spans without the caller's address) |
| `correlation` | `correlation_id`/`trace_id` middleware + context helpers, and the forwarded app instance id |
| `errors` | the uniform RFC 9457 `application/problem+json` error envelope — produce (`NewProblem`), relay (`ParseProblem`/`Relay`), the one-install renderer, the public projection, the `err:domain:reason` taxonomy (extend it with `RegisterReason`), and the `FailureHook` fired for errors this service originates |
| `broker` | `Publisher`/`Dispatch` + `IdempotencyStore` over the frozen event envelope (at-least-once handling, mark-after-success dedup) |
| `broker/natsbroker` | NATS JetStream concrete impl — publish `Transport` + durable pull `Consumer` + `Connect`/`EnsureStream`; **opt-in**, the only package importing `nats.go` |
| `httpclient` | outbound defaults + correlation/app-instance header propagation (`CorrelationOptions`, or `SetCorrelationHeaders` for a hand-built request) |
| `web` | `PathParam` — a route parameter decoded once — and `SecurityHeaders`, the protective headers of a public-facing service |
| `propagation` | dependency-free leaf: carries the correlation id and app instance id across a `context.Context`-only hop (the on-behalf/DPoP client, background jobs) |

### Redelivery — `broker/natsbroker`

A message whose handling fails is delivered again after a wait that starts at 1 s and doubles each time, up to
5 minutes (`ConsumerConfig.FirstRetryDelay`, `MaxRetryDelay`). The number of deliveries is not limited unless
`MaxDeliver` sets a limit. A message that is not a valid envelope is terminated at once and logged as an error, without
its content.

Messages are not handled in order once one of them is waiting. Waiting messages also count towards the server's
`MaxAckPending` (1000 by default): when that many are failing, no new ones are delivered until some succeed or are
ended.

### Secret files that come after the service

A secret given as `<NAME>_FILE` is read once, at the start. Where another container writes the file (a secrets agent
beside the service, say) either of the two may be first, so the start waits: until every file the environment names in
this way is there and has content, for `SECRET_FILE_WAIT` at most (`30s` when unset, `0` to not wait). It says on
standard error which variables it waits for, never a path or a value.

The wait decides nothing: a file that never comes is read as not set, as without it, and the service's own validation
says whether it can start. Not waited for are a variable whose value is given directly (`<NAME>` beside `<NAME>_FILE`),
`SSL_CERT_FILE`, and the ones a service names as files it can do without:

```go
config.New(config.WithoutWaitFor("FIRST_PERSON_FILE"))
```

The framework's `health` command loads the same configuration and never waits, so a service that runs without one of
its files stays healthy. A service told to stop while it waits stops only when the wait ends or it is killed; nothing is
open yet by then. A file that is named inside a configuration file, not by a variable, is not waited for.

A test that names a missing file on purpose sets `SECRET_FILE_WAIT` to `0`, or it takes the half minute.

### What never reaches the log

Fields named for credentials, secrets and document content are dropped and personal data is masked.

The query of a request is not in the request log at all: `Setup` cuts it, and the query and fragment of the
referrer, before the framework writes its line. Handlers still read both, and a redirect keeps its query. It
holds for routes registered after `Setup`, on an app whose request logger was installed before it, as
`server.New` does. Anything that runs after the handler (a stream writer, a hijack handler, a goroutine kept by it)
reads the query before the handler returns.

A request the server refuses before routing it is reported with its raw bytes in the error; the redacting logger
replaces them, so the line says why it was refused and between which addresses, and nothing of the request but a
host or port that is not valid. A line written through the HTTP server's own `ctx.Logger()` begins with the whole
address and is not covered: log with `ctx.Log()`.

In every other address a line holds (in a message or an error's text, say), the values of sign-in query
parameters such as `state`, `code` and `ticket` are masked and the rest stays;
`observability.DefaultRedactionPolicy` holds the lists. So do not log an address whose query holds what a
person typed.

A DPoP nonce challenge (`DPoP-Nonce` with `error="use_dpop_nonce"`, both set with `ctx.Header.SetAlways`
before `ctx.Error`) is logged at debug level; every other refusal stays a warning.

### Headers of a public-facing service — `web.SecurityHeaders`

`Setup` does not install it; the service that browsers reach takes it itself, before it registers its routes:

```go
a.UsePriority(web.SecurityHeaders)
```

Every answer then carries `X-Content-Type-Options: nosniff`,
`Referrer-Policy: strict-origin-when-cross-origin` and `X-Frame-Options: DENY`, errors, redirects, 404 and 405
included. A value the handler sets stays, also on the answer a panic or an error rendered further out puts in its
place. `app.Use` works too for the routes registered after it, but misses the refusals of a middleware registered earlier, such as the
framework's rate limit. What the server answers before a request reaches the router carries none of them.

It sends no `Strict-Transport-Security`. That header is a statement about the HTTPS host, for the proxy that
ends TLS to make: the service behind it usually speaks plain HTTP and does not know which host names and
subdomains are served over HTTPS, and a browser holds to the statement for as long as it says. It sends no
`Content-Security-Policy` either: a service that answers pages has its own.

### Error auditing — `Options.OnFailure`

A service that wants a record of every error it returns sets one hook; the kit calls it and
stores nothing itself, so the service keeps its own store and taxonomy:

```go
platform.Setup(a.App, platform.Options{
    Config:    a.config.BaseConfiguration,
    OnFailure: func(ctx *azugo.Context, evt pkerrors.FailureEvent) { audit.Queue(evt) },
})
```

The hook fires **only for errors this service originates** — a relayed downstream error is
audited at its origin, not again at every hop. `FailureEvent` is self-contained (service,
endpoint, method, code, message, status, app instance, correlation id, trace id, UTC
timestamp), so a hook can hand the struct to a worker and never touch the request context.
It runs synchronously before the response is written: hand off, do not write inline. See
[`SKILL.md`](./SKILL.md) §4.5.

### App instance id

Callers may send `X-App-Instance-Id` to identify the installation of the calling
application. The correlation middleware validates it, puts it on every log line and on the
request span, and forwards it on outbound calls, so one installation's calls are findable
across services. It is **opaque, client-supplied and unauthenticated** — telemetry, never
an input to an authorization, quota, or trust decision. It is never minted locally: absent
means absent.

## Develop

```sh
go build ./...
go test ./...
go vet ./...
```

## Contributing

Bug reports and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) names the gate a
change has to pass, what a change to this library needs, and the sign-off every commit carries.

Suspected vulnerabilities go through the private route in [SECURITY.md](SECURITY.md) — never a
public issue.

## License

MIT — see [LICENSE](./LICENSE).
