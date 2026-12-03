package authz_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
)

const (
	getNote    = "/notes.v1.NoteService/Get"
	deleteNote = "/notes.v1.NoteService/Delete"
	pingNote   = "/notes.v1.NoteService/Ping"
	listNotes  = "/notes.v1.NoteService/List"
	getOrder   = "GET /orders/:id"

	exportAudit = "/audit.v1.Audit/Export"

	scopeRead  = "notes:read"
	scopeWrite = "notes:write"
	roleAdmin  = "admin"
)

func as(scopes []string, roles ...string) context.Context {
	return verifier.ContextWithPrincipal(context.Background(), &verifier.Principal{Subject: "u-1", Scopes: scopes, Roles: roles})
}

func rules() authz.Rules {
	return authz.Rules{
		getNote:                   authz.AnyScope(scopeRead, scopeWrite),
		deleteNote:                authz.Role(roleAdmin),
		pingNote:                  authz.Public(),
		"/notes.v1.NoteService/*": authz.Authenticated(),
		exportAudit:               authz.AllScopes("audit:read", "audit:export"),
		getOrder: authz.Func(func(_ context.Context, p *verifier.Principal) error {
			if p.Subject != "u-1" {
				return errors.New("not the owner")
			}
			return nil
		}),
		"/billing.v1.Billing/Refund": {},
	}
}

func TestRules_Authorize(t *testing.T) {
	t.Parallel()

	anonymous := context.Background()

	tests := map[string]struct {
		ctx       context.Context //nolint:containedctx // the caller is the input
		procedure string
		want      apperrors.Code
	}{
		"any-of scope held":              {as([]string{scopeWrite}), getNote, ""},
		"any-of scope missing":           {as([]string{"other"}), getNote, apperrors.CodePermissionDenied},
		"role held":                      {as(nil, roleAdmin), deleteNote, ""},
		"role missing":                   {as([]string{scopeRead}), deleteNote, apperrors.CodePermissionDenied},
		"all-of scopes held":             {as([]string{"audit:read", "audit:export"}), exportAudit, ""},
		"all-of scopes, one missing":     {as([]string{"audit:read"}), exportAudit, apperrors.CodePermissionDenied},
		"public, no caller":              {anonymous, pingNote, ""},
		"needs a caller, has none":       {anonymous, getNote, apperrors.CodeUnauthenticated},
		"prefix rule":                    {as(nil), listNotes, ""},
		"prefix rule, no caller":         {anonymous, listNotes, apperrors.CodeUnauthenticated},
		"exact rule wins over a prefix":  {as(nil), deleteNote, apperrors.CodePermissionDenied},
		"func allows":                    {as(nil), getOrder, ""},
		"no rule is refused":             {as(nil, roleAdmin), "/other.v1.Other/Do", apperrors.CodePermissionDenied},
		"a prefix is not a name prefix":  {as(nil, roleAdmin), "/notes.v1.NoteServiceInternal/Get", apperrors.CodePermissionDenied},
		"the zero rule refuses everyone": {as(nil, roleAdmin), "/billing.v1.Billing/Refund", apperrors.CodePermissionDenied},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := rules().Authorize(tt.ctx, tt.procedure)
			testza.AssertEqual(t, tt.want, apperrors.CodeOf(err))
		})
	}
}

func TestRules_RefusalKeepsTheReasonOffTheWire(t *testing.T) {
	t.Parallel()

	err := rules().Authorize(as([]string{"other"}), getNote)

	testza.AssertEqual(t, "permission denied", err.Error())
	testza.AssertContains(t, errors.Unwrap(err).Error(), scopeRead)
}

func TestRules_FuncMayAnswerInItsOwnWords(t *testing.T) {
	t.Parallel()

	own := authz.Rules{getOrder: authz.Func(func(context.Context, *verifier.Principal) error {
		return apperrors.NotFound("order not found")
	})}

	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.CodeOf(own.Authorize(as(nil), getOrder)))
}

func TestRules_IsPublic(t *testing.T) {
	t.Parallel()

	testza.AssertTrue(t, rules().IsPublic(pingNote))
	testza.AssertFalse(t, rules().IsPublic(getNote))
	testza.AssertFalse(t, rules().IsPublic("/other.v1.Other/Do"))
}

func TestRules_CoversNamesEveryProcedureWithoutARule(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, rules().Covers(context.Background(), []string{getNote, listNotes, pingNote, getOrder}))

	err := rules().Covers(context.Background(), []string{getNote, "/other.v1.Other/Do", "GET /health/deep"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "/other.v1.Other/Do, GET /health/deep")
	testza.AssertNotContains(t, err.Error(), getNote)
}

// Rules satisfies all three contracts a server looks for.
var (
	_ authz.Authorizer       = authz.Rules{}
	_ authz.Coverage         = authz.Rules{}
	_ authz.PublicProcedures = authz.Rules{}
)

// Authorization runs on every request, so allowing one must not allocate.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestRules_AllowingACallDoesNotAllocate(t *testing.T) {
	if testing.CoverMode() != "" {
		t.Skip("coverage instrumentation allocates")
	}

	table, ctx := rules(), as([]string{scopeRead}, roleAdmin)

	for _, procedure := range []string{getNote, deleteNote, pingNote, exportAudit} {
		allocs := testing.AllocsPerRun(100, func() { _ = table.IsPublic(procedure) })
		testza.AssertEqual(t, 0.0, allocs, procedure)
	}

	for _, procedure := range []string{getNote, deleteNote, pingNote} {
		allocs := testing.AllocsPerRun(100, func() {
			if err := table.Authorize(ctx, procedure); err != nil {
				t.Fatal(err)
			}
		})
		testza.AssertEqual(t, 0.0, allocs, procedure)
	}
}
