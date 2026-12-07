// Package gdprchildren is GDPR children's consent (Art. 8) for Laravel for Go: keep the age from
// age checks that expire (never the document or birth date), apply the age of digital consent of
// each member state, require a verified guardian link below it, treat users with no age result as
// children when the service is likely used by them, allow profiling only for reliably verified
// adults, and guard routes with EnsureVerifiedAdult.
package gdprchildren

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-privacy"
)

// AssuranceMethod is how an age was checked.
type AssuranceMethod string

const (
	// SelfDeclaration is never a reliable age check.
	SelfDeclaration AssuranceMethod = "self_declaration"
	// OSSignal is the operating system's age signal.
	OSSignal AssuranceMethod = "os_signal"
	// StoreSignal is the app store's age signal.
	StoreSignal          AssuranceMethod = "store_signal"
	Document             AssuranceMethod = "document"
	FacialEstimation     AssuranceMethod = "facial_estimation"
	VerifiableCredential AssuranceMethod = "verifiable_credential"
	// Guardian is the age stated by a linked, verified guardian.
	Guardian AssuranceMethod = "guardian"
)

// ConsentAges is the age of digital consent per member state (Art. 8(1): 16 unless lowered, never
// below 13). Check the current national law before relying on these values.
var ConsentAges = map[string]int{
	"AT": 14, "BE": 13, "BG": 14, "HR": 16, "CY": 14, "CZ": 15, "DK": 13, "EE": 13, "FI": 13, "FR": 15,
	"DE": 16, "GR": 15, "HU": 16, "IE": 16, "IT": 14, "LV": 13, "LT": 14, "LU": 16, "MT": 13, "NL": 16,
	"PL": 16, "PT": 13, "RO": 16, "SK": 16, "SI": 15, "ES": 14, "SE": 13, "IS": 13, "LI": 16, "NO": 13,
}

// Config is the package config.
type Config struct {
	// ConsentAge (GDPR_CHILDREN_CONSENT_AGE, default 16) applies when the country is unknown or
	// not listed.
	ConsentAge int
	// ConsentAges per country (ISO 3166-1 alpha-2, upper case), default ConsentAges.
	ConsentAges map[string]int
	// ReliableMethods count as reliable age checks. Never self-declaration.
	ReliableMethods []AssuranceMethod
	// ValidFor is how long a result stays valid, per method (missing or zero = forever).
	ValidFor map[AssuranceMethod]privacy.Period
	// LikelyAccess (GDPR_CHILDREN_LIKELY_ACCESS, default true): the service is likely used by
	// children, so users with no age result are treated as children where it matters.
	LikelyAccess bool
	// VerifyURL (GDPR_CHILDREN_VERIFY_URL) is where EnsureVerifiedAdult sends users; empty = 403.
	VerifyURL string
	// UserKind is the privacy.Subject kind of the logged-in user (auth.ID) in the middleware;
	// default User.
	UserKind string
}

// DefaultConfig is 16, the member state ages, a year for checks and 30 days for signals.
func DefaultConfig() Config {
	return Config{
		ConsentAge:      16,
		ConsentAges:     maps.Clone(ConsentAges),
		ReliableMethods: []AssuranceMethod{OSSignal, StoreSignal, Document, FacialEstimation, VerifiableCredential},
		ValidFor: map[AssuranceMethod]privacy.Period{
			SelfDeclaration: privacy.Years(1), OSSignal: privacy.Days(30), StoreSignal: privacy.Days(30),
			Document: privacy.Years(1), FacialEstimation: privacy.Years(1), VerifiableCredential: privacy.Years(1),
			Guardian: privacy.Years(1),
		},
		LikelyAccess: true,
		UserKind:     "User",
	}
}

// Package registers the migration and gdpr:children.
type Package struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, config: DefaultConfig()}
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// Register reads GDPR_CHILDREN_*, adds the migration, the command and the service.
func (p *Package) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.ConsentAge = env.Int("GDPR_CHILDREN_CONSENT_AGE", cfg.ConsentAge)
	cfg.LikelyAccess = env.Bool("GDPR_CHILDREN_LIKELY_ACCESS", true)
	cfg.VerifyURL = env.String("GDPR_CHILDREN_VERIFY_URL", "")
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(&ChildrenCommand{})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

func now(ctx context.Context) time.Time { return date.Now(ctx).UTC() }

// AgeAssurance is one age check: the age at AssuredAt, never what was used to reach it
// (Art. 5(1)(c)).
type AgeAssurance struct {
	ID          int64
	SubjectType string
	SubjectID   string
	Age         int
	Method      AssuranceMethod
	Provider    *string
	AssuredAt   time.Time
	ExpiresAt   *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (AgeAssurance) TableName() string { return "gdpr_age_assurances" }

// CurrentAge is the checked age plus the whole years since the check (a lower bound).
func (a AgeAssurance) CurrentAge(at time.Time) int {
	then, at := a.AssuredAt.UTC(), at.UTC()
	years := at.Year() - then.Year()
	if at.Month() < then.Month() || (at.Month() == then.Month() && at.Day() < then.Day()) {
		years--
	}
	return a.Age + max(years, 0)
}

func (a AgeAssurance) valid(at time.Time) bool { return a.ExpiresAt == nil || a.ExpiresAt.After(at) }

// GuardianLink links a child to the holder of parental responsibility. Only a verified,
// unrevoked link counts.
type GuardianLink struct {
	ID           int64
	MinorType    string
	MinorID      string
	GuardianType string
	GuardianID   string
	Relationship *string
	VerifiedAt   *time.Time
	RevokedAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (GuardianLink) TableName() string { return "gdpr_guardian_links" }

func (l GuardianLink) IsActive() bool { return l.VerifiedAt != nil && l.RevokedAt == nil }

// VerifyLink marks the link as verified with reasonable efforts (Art. 8(2)).
func VerifyLink(ctx context.Context, l *GuardianLink) error {
	return model.Update(ctx, l, db.Values{"verified_at": now(ctx)})
}

// RevokeLink revokes the link.
func RevokeLink(ctx context.Context, l *GuardianLink) error {
	return model.Update(ctx, l, db.Values{"revoked_at": now(ctx)})
}

// Assure records the result of an age check; provider may be empty. Pass the age, never the
// document.
func (p *Package) Assure(ctx context.Context, subject privacy.Subject, age int, method AssuranceMethod, provider string) (AgeAssurance, error) {
	if age < 0 || age > 130 {
		return AgeAssurance{}, fmt.Errorf("gdprchildren: invalid age [%d]", age)
	}
	at := now(ctx)
	a := AgeAssurance{SubjectType: subject.Kind, SubjectID: subject.ID, Age: age, Method: method, AssuredAt: at}
	if provider != "" {
		a.Provider = &provider
	}
	if period := p.config.ValidFor[method]; !period.IsZero() {
		expires := at.AddDate(period.Years, period.Months, period.Days)
		a.ExpiresAt = &expires
	}
	err := model.Create(ctx, &a)
	return a, err
}

// decide returns the subject's age (-1 when unknown) and whether a reliable method backs it.
// Reliable results outweigh self-declaration; among the counted results, the youngest wins.
func (p *Package) decide(ctx context.Context, subject *privacy.Subject) (int, bool, error) {
	if subject == nil {
		return -1, false, nil
	}
	all, err := model.Query[AgeAssurance]().WhereEq("subject_type", subject.Kind).WhereEq("subject_id", subject.ID).Get(ctx)
	if err != nil {
		return -1, false, err
	}
	at := now(ctx)
	var valid, reliable []AgeAssurance
	for _, a := range all {
		if !a.valid(at) {
			continue
		}
		valid = append(valid, a)
		if slices.Contains(p.config.ReliableMethods, a.Method) {
			reliable = append(reliable, a)
		}
	}
	counted := valid
	if reliable != nil {
		counted = reliable
	}
	age := -1
	for _, a := range counted {
		if current := a.CurrentAge(at); age < 0 || current < age {
			age = current
		}
	}
	return age, reliable != nil, nil
}

// Age is the subject's current age; known is false for nil or no valid result.
func (p *Package) Age(ctx context.Context, subject *privacy.Subject) (age int, known bool, err error) {
	age, _, err = p.decide(ctx, subject)
	return age, age >= 0, err
}

// IsVerifiedAdult reports that a reliable method says 18 or more.
func (p *Package) IsVerifiedAdult(ctx context.Context, subject *privacy.Subject) (bool, error) {
	age, reliable, err := p.decide(ctx, subject)
	return reliable && age >= 18, err
}

// TreatAsMinor reports a known minor, or an unknown age when the service is likely used by
// children.
func (p *Package) TreatAsMinor(ctx context.Context, subject *privacy.Subject) (bool, error) {
	age, known, err := p.Age(ctx, subject)
	if !known {
		return p.config.LikelyAccess, err
	}
	return age < 18, err
}

// ConsentAge is the age of digital consent of a member state (Art. 8(1)); "" or an unlisted
// country gets the default.
func (p *Package) ConsentAge(country string) int {
	if age, ok := p.config.ConsentAges[strings.ToUpper(country)]; ok {
		return age
	}
	return p.config.ConsentAge
}

// BelowConsentAge reports an age below the country's age of digital consent (unknown counts as
// below when LikelyAccess).
func (p *Package) BelowConsentAge(ctx context.Context, subject *privacy.Subject, country string) (bool, error) {
	age, known, err := p.Age(ctx, subject)
	if !known {
		return p.config.LikelyAccess, err
	}
	return age < p.ConsentAge(country), err
}

// NeedsParentalConsent: consent given by this user alone is not valid; it must be given or
// authorised by the holder of parental responsibility (Art. 8(1)), here a verified guardian link.
func (p *Package) NeedsParentalConsent(ctx context.Context, subject privacy.Subject, country string) (bool, error) {
	below, err := p.BelowConsentAge(ctx, &subject, country)
	if err != nil || !below {
		return false, err
	}
	has, err := HasGuardian(ctx, subject)
	return !has, err
}

// CanConsent reports that the subject's own consent is valid (false for nil).
func (p *Package) CanConsent(ctx context.Context, subject *privacy.Subject, country string) (bool, error) {
	if subject == nil {
		return false, nil
	}
	needs, err := p.NeedsParentalConsent(ctx, *subject, country)
	return !needs, err
}

// AllowsProfiling: no advertising based on profiling for minors (DSA Art. 28(2)), only verified
// adults.
func (p *Package) AllowsProfiling(ctx context.Context, subject *privacy.Subject) (bool, error) {
	return p.IsVerifiedAdult(ctx, subject)
}

func activeLinks(minor privacy.Subject) *model.Builder[GuardianLink] {
	return model.Query[GuardianLink]().WhereEq("minor_type", minor.Kind).WhereEq("minor_id", minor.ID).
		WhereNotNull("verified_at").WhereNull("revoked_at")
}

// HasGuardian reports an active guardian link.
func HasGuardian(ctx context.Context, minor privacy.Subject) (bool, error) {
	return activeLinks(minor).Exists(ctx)
}

// Link links a child to the holder of parental responsibility. Only a verified link counts (or
// call VerifyLink once checked with reasonable efforts, Art. 8(2)).
func Link(ctx context.Context, minor, guardian privacy.Subject, relationship string, verified bool) (GuardianLink, error) {
	l := GuardianLink{MinorType: minor.Kind, MinorID: minor.ID, GuardianType: guardian.Kind, GuardianID: guardian.ID}
	if relationship != "" {
		l.Relationship = &relationship
	}
	if verified {
		at := now(ctx)
		l.VerifiedAt = &at
	}
	err := model.Create(ctx, &l)
	return l, err
}

// Guardians returns the child's active guardians.
func Guardians(ctx context.Context, minor privacy.Subject) ([]privacy.Subject, error) {
	links, err := activeLinks(minor).Get(ctx)
	guardians := make([]privacy.Subject, len(links))
	for i, l := range links {
		guardians[i] = privacy.Subject{Kind: l.GuardianType, ID: l.GuardianID}
	}
	return guardians, err
}

// MissingParentalConsent lists the subjects with a valid age result below the default consent age
// and no verified guardian.
func (p *Package) MissingParentalConsent(ctx context.Context) ([]privacy.Subject, error) {
	// ponytail: loads every result; paginate by subject if the table grows large.
	all, err := model.Query[AgeAssurance]().OrderBy("id").Get(ctx)
	if err != nil {
		return nil, err
	}
	at := now(ctx)
	var subjects []privacy.Subject
	for _, a := range all {
		s := privacy.Subject{Kind: a.SubjectType, ID: a.SubjectID}
		if a.valid(at) && !slices.Contains(subjects, s) {
			subjects = append(subjects, s)
		}
	}
	missing := []privacy.Subject{}
	for _, s := range subjects {
		needs, err := p.NeedsParentalConsent(ctx, s, "")
		if err != nil {
			return nil, err
		}
		if needs {
			missing = append(missing, s)
		}
	}
	return missing, nil
}

// EnsureVerifiedAdult lets only reliably verified adults through: the others go to
// GDPR_CHILDREN_VERIFY_URL, or get a 403.
type EnsureVerifiedAdult struct{}

func (EnsureVerifiedAdult) Handle(r *web.Request, next web.Next) *web.Response {
	p := From(r)
	var user *privacy.Subject
	if id := auth.ID(r); id != "" {
		user = &privacy.Subject{Kind: p.config.UserKind, ID: id}
	}
	adult, err := p.IsVerifiedAdult(r, user)
	if err != nil {
		return web.Fail(err)
	}
	if adult {
		return next(r)
	}
	if p.config.VerifyURL != "" && !r.WantsJSON() {
		return web.Redirect(p.config.VerifyURL)
	}
	return web.Abortf(http.StatusForbidden, "Age verification required.")
}

// ErrParentalConsentMissing is what gdpr:children fails with when it lists anyone.
var ErrParentalConsentMissing = errors.New("gdprchildren: parental authorisation missing")

type row struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Age  int    `json:"age"`
}

// ChildrenCommand is gdpr:children [--json]: users below the age of digital consent without
// parental authorisation. Fails when there are any.
type ChildrenCommand struct{ json bool }

func (*ChildrenCommand) Name() string { return "gdpr:children" }
func (*ChildrenCommand) Description() string {
	return "List users below the age of digital consent without a verified guardian (GDPR Art. 8)"
}
func (c *ChildrenCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.json, "json", false, "Print JSON")
}
func (c *ChildrenCommand) Run(ctx context.Context, out *console.Console) error {
	p := From(ctx)
	missing, err := p.MissingParentalConsent(ctx)
	if err != nil {
		return err
	}
	rows := []row{}
	for _, s := range missing {
		age, _, err := p.Age(ctx, &s)
		if err != nil {
			return err
		}
		rows = append(rows, row{s.Kind, s.ID, age})
	}
	if c.json {
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return err
		}
		out.Line(string(b))
	} else {
		out.Linef("%d user(s) below the age of digital consent (%d) without parental authorisation.", len(rows), p.ConsentAge(""))
		for _, r := range rows {
			out.Linef("  %s#%s age %d", r.Type, r.ID, r.Age)
		}
	}
	if len(rows) > 0 {
		return ErrParentalConsentMissing
	}
	return nil
}

// Migrations creates gdpr_age_assurances and gdpr_guardian_links.
var Migrations = []db.Migration{{Name: "2026_12_07_500000_create_gdpr_children_tables", Run: func(ctx context.Context) error {
	return errors.Join(
		schema.Create(ctx, "gdpr_age_assurances", func(t *schema.Blueprint) {
			t.ID()
			t.String("subject_type")
			t.String("subject_id")
			t.Integer("age")
			t.String("method").Length(30)
			t.String("provider").Nullable()
			t.Timestamp("assured_at")
			t.Timestamp("expires_at").Nullable()
			t.Timestamps()
			t.Index("subject_type", "subject_id")
		}),
		schema.Create(ctx, "gdpr_guardian_links", func(t *schema.Blueprint) {
			t.ID()
			t.String("minor_type")
			t.String("minor_id")
			t.String("guardian_type")
			t.String("guardian_id")
			t.String("relationship").Nullable()
			t.Timestamp("verified_at").Nullable()
			t.Timestamp("revoked_at").Nullable()
			t.Timestamps()
			t.Index("minor_type", "minor_id")
			t.Index("guardian_type", "guardian_id")
		}),
	)
}}}
