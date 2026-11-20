---
title: Generating Config Docs
description: Generate drift-proof config documentation and a JSON Schema for your service's modules with pkg/reflectcfg.
---

`github.com/Vilsol/lakta/pkg/reflectcfg` is the reflection library behind lakta's own `docgen`. It is public, so any service built on lakta can generate accurate config documentation — field names, types, defaults, env-var names, descriptions — and a Draft 2020-12 JSON Schema for the exact set of modules it registers, lakta built-ins and its own alike.

Generated docs cannot drift: names and defaults come from the config structs, env-var names from each module's `ConfigPath()`, and descriptions from the Go doc comments on config fields.

## Requirements

Your modules already qualify if they follow the standard module contract:

- a package-level `NewDefaultConfig()`,
- `ConfigPath()` on `*Module` (the `lakta.Configurable` half; embedding `config.Base` supplies it),
- `koanf` struct tags (plus optional `required`/`enum`/`secret`/`reload` tags).

Doc comments on the `Config` struct and its fields become the descriptions. The first paragraph of a comment is used, without its trailing period. A comment that follows the Go convention of starting with the name of what it documents loses that name, so `// MaxIdle closes idle connections.` reads "Closes idle connections"; the name stays where it heads a noun phrase (`// Host to bind.`). A description that then opens with a plain lowercase word is capitalized, and one that opens with an identifier, acronym or number (`gRPC`, `max_conns`, `TTL`, `0`) is left as written. A `koanf:"-"` field tagged `code_only:"WithXxx"` is documented as a code-only option, with the doc comment and parameter types of the `WithXxx` function. Source must be resolvable via `go list` (module cache, `replace`, or workspace — any normal build environment); a package whose source cannot be found is still documented, without descriptions.

## The generator

Add a small program to your service, e.g. `tools/docgen/main.go`:

```go
package main

import (
	"os"

	"github.com/Vilsol/lakta/pkg/config"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/reflectcfg"

	"example.com/myservice/pkg/app"
	"example.com/myservice/pkg/mymodule"
)

func main() {
	entries := []reflectcfg.Entry{
		reflectcfg.FromModule(grpcserver.NewModule(), grpcserver.NewDefaultConfig()),
		reflectcfg.FromModule(mymodule.NewModule(), mymodule.NewDefaultConfig()),
		reflectcfg.FromModule(config.Bind[app.Limits]("app", "limits"), app.Limits{MaxItems: 100}),
	}

	out := reflectcfg.Reflect(entries)

	if err := reflectcfg.EncodeSchema(os.Stdout, out, "https://example.com/myservice.schema.json"); err != nil {
		os.Exit(1)
	}
}
```

`FromModule` pairs a declared `ConfigPath()` with a default config value, so category, type, and env-var names are taken from the same source the runtime uses to load config. It accepts anything with a `ConfigPath()`: a module, or a `config.Bind` binding. For a module path (`modules.<category>.<type>.<instance>`) the instance segment is documented as `<name>`. Any other path, such as the `app.limits` above, is documented as given, so application config appears with its real keys and environment variables.

`EncodeYAML` emits the doc tree instead of a schema if you want to render docs pages from it.

## What you get

Given a module whose `ConfigPath()` is `modules.custom.widget.<instance>` and this config struct:

```go
// Config configures the widget module.
type Config struct {
	// Host is the bind address.
	Host string `koanf:"host"`
	// Port is the listen port.
	Port int `koanf:"port" required:"true"`
	// Caches declares named caches.
	Caches map[string]Cache `koanf:"caches" reload:"true"`
	Name   string           `koanf:"-"`
}

// Cache configures one named cache.
type Cache struct {
	// TTL expires entries after a write.
	TTL time.Duration `koanf:"ttl"`
}

func NewDefaultConfig() Config {
	return Config{Host: "0.0.0.0", Port: 8080, Name: "default"}
}
```

`Reflect` + `EncodeYAML` produce:

```yaml
modules:
  - category: custom
    type: widget
    package: example.com/myservice/pkg/widget
    configPath: modules.custom.widget.<name>
    description: Configures the widget module
    fields:
      - key: host
        type: string
        default: 0.0.0.0
        envVar: LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__HOST
        description: Is the bind address
      - key: port
        type: int
        default: "8080"
        required: true
        envVar: LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__PORT
        description: Is the listen port
      - key: caches
        type: map[string]widget.Cache
        reloadable: true
        description: Declares named caches
        fields:
          - key: <name>
            type: widget.Cache
            reloadable: true
            description: Configures one named cache
            fields:
              - key: ttl
                type: time.Duration
                default: 0s
                reloadable: true
                envVar: LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__CACHES__<NAME>__TTL
                description: Expires entries after a write
```

The tree is nested the way the keys are written in YAML:

- **Nested structs** (a struct field with a `koanf` tag, plain or `*T` pointer — the idiom for optional blocks — from any package) carry their keys under `fields`. A pointer block is documented even when its default is nil.
- **Maps of structs** (`map[string]T`) have one child keyed `<name>` (`reflectcfg.MapKeyPlaceholder`) that stands for an entry. Its keys are env-addressable through the entry's name, and document zero defaults.
- **Slices of structs** (`[]T`) have one child keyed `[]` (`reflectcfg.SliceItemKey`) that stands for an item. Its keys have no env var, because a list of blocks can only be written in a config file, and take their defaults from the first element of the default slice.
- **Defaults** come from the value passed with the entry. A scalar always renders, zero included (`false`, `0`, `0s`), so "defaults to zero" is told apart from "has no default"; a required key at its zero value has none. Slices and maps of plain scalars render as JSON.
- **Secrets** (`secret:"true"`) are marked `secret: true`.
- **Reloadable settings** (`reload:"true"`) are marked `reloadable: true`. A tag on a block, map or slice covers every key under it. See [Reloadable settings](/lakta/core-concepts/configuration/#reloadable-settings).
- **Native blocks** (a `config.Native[T]` field, see [Exposing a library's config struct](/lakta/guides/custom-module/#exposing-a-librarys-config-struct)) are marked `native: true`, with `type` naming the library struct. Their keys are the plain-data fields of that struct, without the ones the config reserves, described by the library's own doc comments. A key has a `default` only where `NewDefaultConfig` sets one; any other is left to the library. None is marked reloadable.
- **Code-only options** are listed under `codeOnly` with the option name, what it takes, and its doc comment — and are excluded from the schema.

An entry at a non-module path has no `category` or `type`:

```yaml
  - package: example.com/myservice/pkg/app
    configPath: app.limits
    fields:
      - key: max_items
        type: int
        default: "100"
        envVar: LAKTA_APP__LIMITS__MAX_ITEMS
```

`EncodeSchema` emits the same information as a Draft 2020-12 JSON Schema that accepts what the loader accepts:

- one `$defs` entry per module type, shared by its instances under `modules.<category>.<type>.<instance>`;
- every object closed (`additionalProperties: false`), so an unknown key is flagged at any depth, as is a category or type that is not among the entries;
- `required` from `required:"true"` tags and enum values from `enum` tags (a non-required enum also accepts the empty string, as the loader does). The schema lists each value in its canonical spelling only: the loader also accepts a different case, such as `INFO` for `info`, which a schema validator flags;
- a duration pattern for `time.Duration` fields;
- defaults as their JSON type (`9090`, not `"9090"`);
- the sentence "Applied on config reload without a restart" at the end of the `description` of every reloadable key, where an editor shows it on hover;
- config bound at a non-module path placed at that path from the root. The root itself stays open for whatever else the application keeps there.

## Descriptions in describe mode

[Describe mode](/lakta/core-concepts/configuration/#describe-mode) (`LAKTA_DESCRIBE=config`) runs in the deployed binary, where there is no Go source to read doc comments from, so `reflectcfg.Describe` lists keys, effective values, defaults, origins and env vars without descriptions. To include them, extract the descriptions where the source is available and hand them to `DescribeWith`:

```go compile=skip
// In a generator or test, with the Go toolchain and source tree available:
docs := reflectcfg.SourceDescriptions(grpcserver.NewDefaultConfig(), mymodule.NewDefaultConfig())

// In the service, with docs embedded in the binary (for example as JSON):
lakta.NewRuntime(modules...).WithDescriber(reflectcfg.DescribeWith(docs)).Run()
```

`Descriptions` is a `map[string]string` keyed `<import path>.<Type>` for a struct and `<import path>.<Type>.<Field>` for a field. `SourceDescriptions` covers the given config structs and every config struct nested in them. Keys without a description are still listed.

## API surface

| Symbol | Purpose |
|---|---|
| `FromModule(mod, cfg) Entry` | Pair the `ConfigPath()` of a module or `config.Bind` binding with its default config value |
| `Entry{Path, Config}` | Explicit form. A module path gets `<name>` as its instance segment, any other path is used verbatim, and an empty path falls back to a module path inferred from the config's package |
| `Reflect(entries) Output` | Build the doc tree |
| `EncodeYAML(w, out)` | Emit the doc tree as YAML |
| `EncodeSchema(w, out, id)` / `BuildSchema(out, id)` | Emit / build a Draft 2020-12 JSON Schema with the given `$id` |
| `MapKeyPlaceholder`, `SliceItemKey` | `<name>` and `[]`, the keys of the element level of a map / slice of config structs |
| `Describe(w, entries)` | `lakta.Describer` for describe mode: one `DescribedField` (`key`, `type`, `value`, `default`, `origin`, `env`, `reloadable`, `secret`) per concrete key |
| `OriginDefault` | `default`, the `origin` of a key no configuration source set |
| `DescribeWith(docs) lakta.Describer` | `Describe` plus a `description` per key |
| `SourceDescriptions(configs...) Descriptions` | Read doc comments of config structs from Go source |

`Config` values may be passed by value or as pointers.

## Keeping it in sync

Two conventions make the output drift-proof:

1. **Share the module list.** Factor your service's module registrations into one function used by both `main()` and the generator, so the docs always cover exactly what the runtime registers.
2. **Check drift in CI.** Wire the generator to `go generate`, commit the output, and fail CI when regeneration changes it:

```sh
go run ./tools/docgen > myservice.schema.json
git diff --exit-code -- myservice.schema.json
```

## IDE validation

Serve the generated schema over HTTPS (or commit it to your repo) and reference it in config files:

```yaml
# yaml-language-server: $schema=https://example.com/myservice.schema.json
modules:
  grpc:
    server:
      default:
        port: 50051
```

Lakta's own schema for the built-in modules is published at `https://vilsol.github.io/lakta/lakta.schema.json` — see the Config Schema reference.
