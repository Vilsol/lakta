package lakta_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
)

func TestInvoke_PanicsWithoutContainer(t *testing.T) {
	t.Parallel()

	testza.AssertFalse(t, lakta.HasInjector(context.Background()))
	testza.AssertPanics(t, func() { _, _ = lakta.Invoke[string](context.Background()) })
}

func TestNewContext_CarriesContainer(t *testing.T) {
	t.Parallel()

	testza.AssertTrue(t, lakta.HasInjector(lakta.NewContext(context.Background())))
}

func TestProvideValue_RegistersValue(t *testing.T) {
	t.Parallel()

	ctx := lakta.NewContext(context.Background())
	lakta.ProvideValue(ctx, "hello")

	val, err := lakta.Invoke[string](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "hello", val)

	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[string]()}, lakta.ProvidedTypes(ctx))
}

func TestProvideValue_DuplicatePanics(t *testing.T) {
	t.Parallel()

	ctx := lakta.NewContext(context.Background())
	lakta.ProvideValue(ctx, 1)

	testza.AssertPanics(t, func() { lakta.ProvideValue(ctx, 2) })
}

func TestInvoke_MissingTypeReturnsError(t *testing.T) {
	t.Parallel()

	_, err := lakta.Invoke[int](lakta.NewContext(context.Background()))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no value of type int")

	testza.AssertPanics(t, func() { lakta.MustInvoke[int](lakta.NewContext(context.Background())) })
}
