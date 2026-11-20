package lakta_test

import (
	"reflect"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
)

// step is the stand-in "middleware" type of these tests.
type step func() string

func named(name string) step { return func() string { return name } }

func built(t *testing.T, slots lakta.Slots) []string {
	t.Helper()

	values, err := slots.Build(lakta.NewContext(t.Context()))
	testza.AssertNil(t, err)

	names := make([]string, 0, len(values))
	for _, v := range values {
		s, ok := lakta.As[step](v.Value)
		testza.AssertTrue(t, ok)
		names = append(names, v.Slot.String()+":"+s())
	}

	return names
}

func TestSlots_RunInSlotOrderNotOptionOrder(t *testing.T) {
	t.Parallel()

	var slots lakta.Slots
	slots.Append(lakta.SlotUser, lakta.ConstructorFor[step]("test", named("mine")))
	slots.Append(lakta.SlotAuth, lakta.ConstructorFor[step]("test", named("jwt")))
	slots.Append(lakta.SlotLimits, lakta.ConstructorFor[step]("test", named("rate")))
	slots.Append(lakta.SlotAuth, lakta.ConstructorFor[step]("test", named("api-key")))

	testza.AssertEqual(t, []string{"limits:rate", "auth:jwt", "auth:api-key", "user:mine"}, built(t, slots))
}

func TestSlots_DefaultsAppendAndReplace(t *testing.T) {
	t.Parallel()

	var slots lakta.Slots
	slots.SetDefault(lakta.SlotErrorBoundary, lakta.ConstructorFor[step]("test", named("builtin")))
	slots.Append(lakta.SlotErrorBoundary, lakta.ConstructorFor[step]("test", named("extra")))
	testza.AssertEqual(t, []string{"error_boundary:builtin", "error_boundary:extra"}, built(t, slots))

	slots.Replace(lakta.SlotErrorBoundary, lakta.ConstructorFor[step]("test", named("own")))
	slots.Append(lakta.SlotErrorBoundary, lakta.ConstructorFor[step]("test", named("after")))
	testza.AssertEqual(t, []string{"error_boundary:own", "error_boundary:after"}, built(t, slots))

	slots.Replace(lakta.SlotErrorBoundary)
	testza.AssertEqual(t, []string{}, built(t, slots))
}

func TestSlots_ConstructorsReceiveDependenciesAndSuppliedValues(t *testing.T) {
	t.Parallel()

	type app struct{ name string }

	var slots lakta.Slots
	slots.Append(lakta.SlotAuth, lakta.ConstructorFor[step]("test", func(repo *ctorRepo) step { return named(repo.dsn) }))
	slots.Append(lakta.SlotUser, lakta.NewConstructor(func(a *app) step { return named(a.name) }, reflectTypeOf[*app]()))

	ctx := lakta.NewContext(t.Context())
	lakta.ProvideValue(ctx, newCtorRepo("from-di"))

	values, err := slots.Build(ctx, &app{name: "supplied"})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, 2, len(values))

	// The module reports them so the runtime orders it after the providers.
	testza.AssertEqual(t, 2, len(slots.Constructors()))
	testza.AssertEqual(t, 1, len(slots.Constructors()[0].Dependencies()))
}

func TestSlots_RequiredSlotMustEndUpFilled(t *testing.T) {
	t.Parallel()

	var slots lakta.Slots
	slots.Require(lakta.SlotAuth, lakta.SlotAuthz)
	slots.Append(lakta.SlotAuth, lakta.ConstructorFor[step]("test", named("jwt")))
	// A constructor that yields nil does not fill its slot.
	slots.Append(lakta.SlotAuthz, lakta.ConstructorFor[step]("test", func() step { return nil }))

	_, err := slots.Build(lakta.NewContext(t.Context()))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: authz")
}

func TestConstructorFor_AcceptsValuesAndConstructorsOnly(t *testing.T) {
	t.Parallel()

	// A plain function of the right shape counts as a ready value.
	plain := lakta.ConstructorFor[step]("test", func() string { return "plain" })
	testza.AssertEqual(t, 0, len(plain.Dependencies()))

	testza.AssertPanics(t, func() { lakta.ConstructorFor[step]("pkg.WithSlot", 42) })
	testza.AssertPanics(t, func() { lakta.ConstructorFor[step]("pkg.WithSlot", func() int { return 1 }) })
}

func reflectTypeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }
