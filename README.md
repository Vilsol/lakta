<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/src/assets/lakta-lockup-dark.svg">
    <img src="docs/src/assets/lakta-lockup.svg" alt="lakta" width="380">
  </picture>
</p>

An opinionated golang microservice framework.

## Installation

Lakta is split into per-integration modules — install only what you use:

```bash
go get github.com/Vilsol/lakta@latest                    # core runtime + config
go get github.com/Vilsol/lakta/pkg/http/fiber@latest     # HTTP (Fiber)
go get github.com/Vilsol/lakta/pkg/workflows/temporal@latest
```

### Contributing

This is a multi-module workspace. After pulling changes that touch
dependencies, run `go work sync`. CI runs every module via `mise run ci-all`.
A change that breaks an exported Go API comes with a regenerated `api-changes.txt`: `mise run apidiff`.

## Libraries

| Purpose              | Name          | Library                              |
|----------------------|---------------|--------------------------------------|
| Log API              | slog          | `log/slog`                           |
| Log Formatter        | tint          | `github.com/lmittmann/tint`          |
| Configuration        | Koanf         | `github.com/knadh/koanf/v2`          |
| Logging              | OpenTelemetry | `go.opentelemetry.io/otel/log`       |
| Metrics              | OpenTelemetry | `go.opentelemetry.io/otel/metric`    |
| Tracing              | OpenTelemetry | `go.opentelemetry.io/otel/trace`     |
| HTTP Server          | Fiber         | `github.com/gofiber/fiber/v3`        |
| GRPC Server          | Google GRPC   | `google.golang.org/grpc`             |
| SQL Database         | squirrel      | `github.com/Masterminds/squirrel`    |
| Postgres Database    | pgx           | `github.com/jackc/pgx/v5`            |
| Health Check         | health-go     | `github.com/hellofresh/health-go/v5` |
| Testing              | testza        | `github.com/MarvinJWendt/testza`     |
| Error Wrapping       | oops          | `github.com/samber/oops`             |
| Goroutine Management | conc          | `github.com/sourcegraph/conc`        |

## Credits

The Lakta gopher is based on the Go gopher, designed by [Renee French](https://reneefrench.blogspot.com/)
([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)). Wordmark set in
[Outfit](https://github.com/Outfitio/Outfit-Fonts) ([SIL OFL](https://openfontlicense.org/)).
