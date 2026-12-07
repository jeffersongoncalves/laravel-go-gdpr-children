![Laravel Go GDPR Children](banners/laravel-go-gdpr-children.png)

# Laravel Go GDPR Children

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-gdpr-children?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-gdpr-children/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-gdpr-children/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-gdpr-children/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-gdpr-children?style=flat-square)](LICENSE.md)

GDPR children's consent (Art. 8) for [Laravel for Go](https://go.laravel.com): keep the age from age checks that expire (never the document or birth date), apply the age of digital consent of each member state, require a verified guardian link below it, treat users with no age result as children when the service is likely used by them, allow profiling only for reliably verified adults, and guard routes with `EnsureVerifiedAdult`. Subjects are [laravel-go-privacy](https://github.com/jeffersongoncalves/laravel-go-privacy) `privacy.Subject` values.

Go port of [jeffersongoncalves/laravel-gdpr-children](https://github.com/jeffersongoncalves/laravel-gdpr-children).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-gdpr-children
```

```go
import "github.com/jeffersongoncalves/laravel-go-gdpr-children"

laravel.Options{
	Packages: []laravel.Package{gdprchildren.New()}, // 2 tables + gdpr:children
}

route.Get("/adult-content", show).Middleware(gdprchildren.EnsureVerifiedAdult{})
```

| Env | Default | |
|---|---|---|
| `GDPR_CHILDREN_CONSENT_AGE` | `16` | Age of digital consent when the country is unknown or not listed |
| `GDPR_CHILDREN_LIKELY_ACCESS` | `true` | Service likely used by children: unknown ages count as children |
| `GDPR_CHILDREN_VERIFY_URL` | | Where `EnsureVerifiedAdult` sends the others (empty: 403) |

The per-country ages (`ConsentAges`, the 30 EEA states, 13 to 16; check the current national law), the reliable methods (OS and store signals, document, facial estimation, verifiable credential; never self-declaration) and how long each result is valid (30 days for signals, a year for the rest) are in `gdprchildren.Config`. The middleware finds the user with `auth.ID` as a `privacy.Subject` of kind `UserKind` (`User`).

## Usage

```go
children := gdprchildren.From(r)
ana := privacy.NewSubject("User", user.ID)

children.Assure(r, ana, 14, gdprchildren.Document, "idnow") // the age, never the document
children.Age(r, &ana)                        // 14, true (reliable results win, the youngest counts)
children.ConsentAge("PT")                    // 13
children.BelowConsentAge(r, &ana, "DE")      // true
children.NeedsParentalConsent(r, ana, "DE")  // below the age and no verified guardian
children.CanConsent(r, &ana, "DE")
children.AllowsProfiling(r, &ana)            // only reliably verified adults
children.TreatAsMinor(r, &ana)

link, _ := gdprchildren.Link(r, ana, mom, "mother", false)
gdprchildren.VerifyLink(r, &link)            // reasonable efforts (Art. 8(2))
gdprchildren.Guardians(r, ana)
```

```bash
your-app gdpr:children [--json]   # fails while anyone lacks parental authorisation
```

Errors come back as `error` (an age outside 0 to 130, query errors). Differences from the PHP package: no Blade views or notifications; subjects are `privacy.Subject` values, not models.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
