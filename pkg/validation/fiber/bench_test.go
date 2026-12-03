package valfiber_test

import (
	"testing"

	valfiber "github.com/Vilsol/lakta/pkg/validation/fiber"
	"github.com/go-playground/validator/v10"
)

func benchValid() *signup {
	return &signup{User: user{Email: validEmail, Address: address{Zip: "12345"}}, Items: []item{{Qty: 1}}}
}

// benchInvalid fails three rules: user.email, user.address.zip and items[0].qty.
func benchInvalid() *signup {
	return &signup{User: user{Email: "not-an-email"}, Items: []item{{Qty: 0}}}
}

// BenchmarkValidate is what c.Bind() pays per request body: the validator
// alone and behind the adapter, for a body that passes and for one that fails
// three rules.
func BenchmarkValidate(b *testing.B) {
	bare, adapted := validator.New(), valfiber.New()

	for _, c := range []struct {
		name string
		body *signup
	}{
		{"valid", benchValid()},
		{"three-violations", benchInvalid()},
	} {
		b.Run("bare/"+c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = bare.Struct(c.body)
			}
		})

		b.Run("valfiber/"+c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = adapted.Validate(c.body)
			}
		})
	}
}
