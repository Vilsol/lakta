package reflectcfg

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
)

const keyAttempts = "attempts"

type pointerRetryCfg struct {
	Attempts int           `koanf:"attempts" required:"true"`
	Delay    time.Duration `koanf:"delay"`
}

type pointerBlockCfg struct {
	Retry *pointerRetryCfg `koanf:"retry"`
}

type pointerElemCfg struct {
	Name  string           `koanf:"name"`
	Retry *pointerRetryCfg `koanf:"retry"`
}

type pointerCollectionCfg struct {
	Policies []pointerElemCfg   `koanf:"policies"`
	Backup   []*pointerRetryCfg `koanf:"backup"`
}

func TestPointerStructBlock(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{
		Path:   collectionTestPath,
		Config: pointerBlockCfg{Retry: &pointerRetryCfg{Attempts: 3, Delay: 5 * time.Second}},
	})

	retry := doc.Fields[0]
	testza.AssertEqual(t, "retry", retry.Key)
	testza.AssertEqual(t, "*reflectcfg.pointerRetryCfg", retry.Type)
	testza.AssertEqual(t, 2, len(retry.Fields))

	attempts := retry.Fields[0]
	testza.AssertEqual(t, keyAttempts, attempts.Key)
	testza.AssertTrue(t, attempts.Required)
	// defaults come from the pointed-to default value
	testza.AssertEqual(t, "3", attempts.Default)
	// pointer blocks are dot-addressable like plain nested structs
	testza.AssertEqual(t, "LAKTA_MODULES__DEMO__POLLER__<NAME>__RETRY__ATTEMPTS", attempts.EnvVar)
	testza.AssertEqual(t, "5s", retry.Fields[1].Default)
}

func TestNilPointerStructBlock(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{Path: collectionTestPath, Config: pointerBlockCfg{}})

	retry := doc.Fields[0]
	// a nil default still documents the block's fields, at their zero values
	testza.AssertEqual(t, 2, len(retry.Fields))
	testza.AssertEqual(t, "0s", retry.Fields[1].Default)
	// except a required key: its zero value is rejected, so it has no default
	testza.AssertEqual(t, "", retry.Fields[0].Default)
}

func TestNilPointerConfig(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{Path: collectionTestPath, Config: (*pointerRetryCfg)(nil)})

	testza.AssertEqual(t, 2, len(doc.Fields))
	testza.AssertEqual(t, "0s", doc.Fields[1].Default)
}

func TestCollectionElementPointerFields(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{
		Path: collectionTestPath,
		Config: pointerCollectionCfg{
			Policies: []pointerElemCfg{{Name: "a", Retry: &pointerRetryCfg{Attempts: 2}}},
			Backup:   []*pointerRetryCfg{{Attempts: 7}},
		},
	})

	// pointer block inside a slice item recurses, without env vars
	retry := doc.Fields[0].Fields[0].Fields[1]
	testza.AssertEqual(t, "retry", retry.Key)
	testza.AssertEqual(t, 2, len(retry.Fields))
	testza.AssertEqual(t, "2", retry.Fields[0].Default)
	testza.AssertEqual(t, "", retry.Fields[0].EnvVar)

	// []*T recurses like []T, defaults from the (dereferenced) first element
	backup := doc.Fields[1]
	testza.AssertEqual(t, "[]*reflectcfg.pointerRetryCfg", backup.Type)
	item := backup.Fields[0]
	testza.AssertEqual(t, "*reflectcfg.pointerRetryCfg", item.Type)
	testza.AssertEqual(t, 2, len(item.Fields))
	testza.AssertEqual(t, "7", item.Fields[0].Default)
}

func TestFieldSchemaPointerStructBlock(t *testing.T) {
	t.Parallel()

	s := fieldSchema(FieldDoc{Type: "*policy.RetryConfig", Fields: []FieldDoc{
		{Key: keyAttempts, Type: goTypeInt, Required: true},
		{Key: "delay", Type: goTypeDuration},
	}})
	testza.AssertEqual(t, jsTypeObject, s.Type)
	testza.AssertEqual(t, jsTypeInteger, s.Properties[keyAttempts].Type)
	testza.AssertEqual(t, []string{keyAttempts}, s.Required)
	testza.AssertEqual(t, false, s.AdditionalProperties)

	// the loader enforces required on a pointer block too, so the schema does
	def := objectSchema([]FieldDoc{
		{Key: "retry", Type: "*policy.RetryConfig", Required: true, Fields: []FieldDoc{{Key: keyAttempts, Type: goTypeInt}}},
	})
	testza.AssertEqual(t, []string{"retry"}, def.Required)
}
