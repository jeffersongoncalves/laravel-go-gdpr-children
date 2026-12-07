package gdprchildren_test

import (
	"slices"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-gdpr-children"
	"github.com/jeffersongoncalves/laravel-go-privacy"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCurrentAgeCountsWholeYears(t *testing.T) {
	a := gdprchildren.AgeAssurance{Age: 14, AssuredAt: time.Date(2024, 6, 10, 0, 0, 0, 0, time.UTC)}
	if got := a.CurrentAge(time.Date(2026, 6, 9, 0, 0, 0, 0, time.UTC)); got != 15 {
		t.Errorf("age = %d", got)
	}
	if got := a.CurrentAge(time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)); got != 16 {
		t.Errorf("age = %d", got)
	}
}

func TestConsentAgeGuardiansAndProfiling(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{gdprchildren.New()},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/adults", func(*web.Request) *web.Response { return web.Text("hello") }).
				Middleware(gdprchildren.EnsureVerifiedAdult{})
		}},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}), laraveltest.RefreshDatabase)
	ctx := client.Context()
	children := gdprchildren.From(ctx)

	for country, want := range map[string]int{"": 16, "pt": 13, "FR": 15, "US": 16} {
		if got := children.ConsentAge(country); got != want {
			t.Errorf("consent age %q = %d", country, got)
		}
	}

	ana, mom := privacy.NewSubject("User", 1), privacy.NewSubject("User", 2)
	if _, known, _ := children.Age(ctx, &ana); known || !must(children.TreatAsMinor(ctx, &ana)) {
		t.Error("unknown, likely access")
	}
	if must(children.CanConsent(ctx, nil, "")) {
		t.Error("guest")
	}
	if _, err := children.Assure(ctx, ana, 131, gdprchildren.Document, ""); err == nil {
		t.Error("invalid age")
	}

	must(children.Assure(ctx, ana, 30, gdprchildren.SelfDeclaration, ""))
	if must(children.IsVerifiedAdult(ctx, &ana)) || must(children.AllowsProfiling(ctx, &ana)) {
		t.Error("self-declaration isn't reliable")
	}
	must(children.Assure(ctx, ana, 14, gdprchildren.Document, "idnow"))
	if age, _, _ := children.Age(ctx, &ana); age != 14 {
		t.Errorf("reliable result wins: %d", age)
	}
	if !must(children.BelowConsentAge(ctx, &ana, "DE")) || must(children.BelowConsentAge(ctx, &ana, "PT")) {
		t.Error("16 in Germany, 13 in Portugal")
	}
	if !must(children.NeedsParentalConsent(ctx, ana, "")) ||
		!slices.Equal(must(children.MissingParentalConsent(ctx)), []privacy.Subject{ana}) {
		t.Error("needs parental consent")
	}
	client.Command("gdpr:children").AssertFailed().
		AssertOutputContains("1 user(s) below the age of digital consent (16) without parental authorisation.")

	pending := must(gdprchildren.Link(ctx, ana, mom, "mother", false))
	if !must(children.NeedsParentalConsent(ctx, ana, "")) {
		t.Error("unverified link")
	}
	ok(t, gdprchildren.VerifyLink(ctx, &pending))
	if !must(children.CanConsent(ctx, &ana, "")) || !slices.Equal(must(gdprchildren.Guardians(ctx, ana)), []privacy.Subject{mom}) ||
		len(must(children.MissingParentalConsent(ctx))) != 0 {
		t.Error("verified guardian")
	}
	if must(children.AllowsProfiling(ctx, &ana)) {
		t.Error("still a minor")
	}
	client.Command("gdpr:children").AssertSuccessful()

	bob := privacy.NewSubject("User", 3)
	must(children.Assure(ctx, bob, 40, gdprchildren.VerifiableCredential, ""))
	if !must(children.IsVerifiedAdult(ctx, &bob)) || !must(children.AllowsProfiling(ctx, &bob)) ||
		!must(children.CanConsent(ctx, &bob, "DE")) {
		t.Error("verified adult")
	}

	client.Get("/adults").AssertStatus(403)
}
