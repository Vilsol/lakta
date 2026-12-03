package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
)

// wildcard ends a key that stands for every procedure under a prefix.
const wildcard = "/*"

// Rules is an Authorizer written as a table: for each procedure, what its
// caller must hold. A key is a procedure, or a prefix ending in "/*" for every
// procedure under it ("/notes.v1.NoteService/*", "GET /admin/*"); the exact
// key wins over a prefix and a longer prefix over a shorter one.
//
//	authz.Rules{
//		"/notes.v1.NoteService/Get":    authz.AnyScope("notes:read"),
//		"/notes.v1.NoteService/Delete": authz.Role("admin"),
//		"/notes.v1.NoteService/Ping":   authz.Public(),
//		"GET /orders/:id":              authz.AnyScope("orders:read"),
//	}
//
// A procedure no key matches is refused, and a server given the table fails
// to start while it serves one: see Covers.
type Rules map[string]Rule

// Rule is what the caller of a procedure must hold. The zero value refuses
// everyone.
type Rule struct {
	public bool
	check  func(ctx context.Context, p *verifier.Principal) error
}

// Public allows any call, with or without a token.
func Public() Rule {
	return Rule{public: true}
}

// Authenticated allows any caller with a valid token.
func Authenticated() Rule {
	return Rule{check: func(context.Context, *verifier.Principal) error { return nil }}
}

// AnyScope allows a caller holding at least one of the scopes.
func AnyScope(scopes ...string) Rule {
	return Rule{check: func(_ context.Context, p *verifier.Principal) error {
		// A plain loop: handing p.HasScope to slices.ContainsFunc allocates a closure per call.
		for _, scope := range scopes { //nolint:modernize // see above
			if p.HasScope(scope) {
				return nil
			}
		}
		return fmt.Errorf("caller holds none of the scopes %v", scopes)
	}}
}

// AllScopes allows a caller holding every one of the scopes.
func AllScopes(scopes ...string) Rule {
	return Rule{check: func(_ context.Context, p *verifier.Principal) error {
		for _, scope := range scopes {
			if !p.HasScope(scope) {
				return fmt.Errorf("caller lacks the scope %q", scope)
			}
		}
		return nil
	}}
}

// Role allows a caller holding at least one of the roles.
func Role(roles ...string) Rule {
	return Rule{check: func(_ context.Context, p *verifier.Principal) error {
		for _, role := range roles { //nolint:modernize // slices.ContainsFunc would allocate a closure per call
			if p.HasRole(role) {
				return nil
			}
		}
		return fmt.Errorf("caller holds none of the roles %v", roles)
	}}
}

// Func allows a caller fn returns nil for; it is the rule for anything the
// others cannot say. fn's error is logged as the reason and never sent: the
// caller is told PERMISSION_DENIED, unless fn returns an AppError of its own.
func Func(fn func(ctx context.Context, p *verifier.Principal) error) Rule {
	return Rule{check: fn}
}

// Authorize applies the rule for procedure to the caller in ctx.
func (r Rules) Authorize(ctx context.Context, procedure string) error {
	rule, ok := r.match(procedure)
	if !ok {
		return apperrors.PermissionDenied("permission denied").WithCause(fmt.Errorf("no authorization rule for %s", procedure))
	}
	if rule.public {
		return nil
	}

	principal, ok := verifier.PrincipalFrom(ctx)
	if !ok {
		return apperrors.Unauthenticated("authentication required")
	}
	if rule.check == nil {
		return apperrors.PermissionDenied("permission denied").WithCause(fmt.Errorf("the rule for %s allows nobody", procedure))
	}

	err := rule.check(ctx, principal)
	if err == nil {
		return nil
	}
	if _, own := errors.AsType[*apperrors.AppError](err); own {
		return err
	}

	return apperrors.PermissionDenied("permission denied").WithCause(err)
}

// IsPublic reports whether procedure takes calls without a token.
func (r Rules) IsPublic(procedure string) bool {
	rule, ok := r.match(procedure)
	return ok && rule.public
}

// Covers fails when any of the procedures has no rule, naming them all.
func (r Rules) Covers(_ context.Context, procedures []string) error {
	var missing []string
	for _, procedure := range procedures {
		if _, ok := r.match(procedure); !ok {
			missing = append(missing, procedure)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	slices.Sort(missing)

	return fmt.Errorf("no authorization rule for: %s (add a rule for each, or authz.Authenticated() / authz.Public() to say so explicitly)",
		strings.Join(missing, ", "))
}

func (r Rules) match(procedure string) (Rule, bool) {
	if rule, ok := r[procedure]; ok {
		return rule, true
	}

	var (
		best  Rule
		found bool
		size  int
	)
	for key, rule := range r {
		prefix, isPrefix := strings.CutSuffix(key, wildcard)
		if isPrefix && len(prefix) >= size && strings.HasPrefix(procedure, prefix+"/") {
			best, found, size = rule, true, len(prefix)
		}
	}

	return best, found
}
