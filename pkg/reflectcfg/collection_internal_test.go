package reflectcfg

import (
	"testing"

	"github.com/MarvinJWendt/testza"
)

const (
	collectionTestPath = "modules.demo.poller.default"
	elemTypeName       = "reflectcfg.collectionElemCfg"
)

type collectionElemCfg struct {
	Host string `koanf:"host" required:"true"`
	Port int    `koanf:"port"`
}

type collectionCfg struct {
	Endpoints []collectionElemCfg          `koanf:"endpoints"`
	Routes    map[string]collectionElemCfg `koanf:"routes"`
}

type collectionGroupCfg struct {
	Endpoints []collectionElemCfg          `koanf:"endpoints"`
	Routes    map[string]collectionElemCfg `koanf:"routes"`
}

type collectionNestedCfg struct {
	Group collectionGroupCfg `koanf:"group"`
}

type collectionTreeCfg struct {
	Name     string                       `koanf:"name"`
	Children map[string]collectionTreeCfg `koanf:"children"`
}

func TestSliceOfStruct(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{
		Path:   collectionTestPath,
		Config: collectionCfg{Endpoints: []collectionElemCfg{{Host: "localhost", Port: 9090}}},
	})

	testza.AssertEqual(t, 2, len(doc.Fields))

	eps := doc.Fields[0]
	testza.AssertEqual(t, "endpoints", eps.Key)
	testza.AssertEqual(t, "[]"+elemTypeName, eps.Type)
	// no env var can set a list of structs, and the Go-syntax blob is dropped
	testza.AssertEqual(t, "", eps.EnvVar)
	testza.AssertEqual(t, "", eps.Default)

	// the item level is its own node, as written in YAML
	testza.AssertEqual(t, 1, len(eps.Fields))
	item := eps.Fields[0]
	testza.AssertEqual(t, SliceItemKey, item.Key)
	testza.AssertEqual(t, elemTypeName, item.Type)
	testza.AssertEqual(t, 2, len(item.Fields))

	host := item.Fields[0]
	testza.AssertEqual(t, keyHost, host.Key)
	testza.AssertTrue(t, host.Required)
	// per-field defaults come from the first element of the default slice
	testza.AssertEqual(t, "localhost", host.Default)
	// list items are not env-addressable
	testza.AssertEqual(t, "", host.EnvVar)

	port := item.Fields[1]
	testza.AssertEqual(t, keyPort, port.Key)
	testza.AssertEqual(t, "9090", port.Default)
	testza.AssertEqual(t, "", port.EnvVar)
}

func TestMapOfStruct(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{
		Path:   collectionTestPath,
		Config: collectionCfg{Routes: map[string]collectionElemCfg{"a": {Port: 1}}},
	})

	routes := doc.Fields[1]
	testza.AssertEqual(t, "routes", routes.Key)
	testza.AssertEqual(t, "map[string]"+elemTypeName, routes.Type)
	testza.AssertEqual(t, "", routes.EnvVar)

	// the <name> level is its own node
	testza.AssertEqual(t, 1, len(routes.Fields))
	entry := routes.Fields[0]
	testza.AssertEqual(t, MapKeyPlaceholder, entry.Key)
	testza.AssertEqual(t, elemTypeName, entry.Type)
	testza.AssertEqual(t, 2, len(entry.Fields))

	// map order is not deterministic, so entries document zero values
	testza.AssertEqual(t, "", entry.Fields[0].Default)
	testza.AssertEqual(t, "0", entry.Fields[1].Default)
	// a map entry is env-addressable by its name
	testza.AssertEqual(t, "LAKTA_MODULES__DEMO__POLLER__<NAME>__ROUTES__<NAME>__HOST", entry.Fields[0].EnvVar)
	testza.AssertEqual(t, "LAKTA_MODULES__DEMO__POLLER__<NAME>__ROUTES__<NAME>__PORT", entry.Fields[1].EnvVar)
}

func TestCollectionsInsideBlock(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{
		Path:   collectionTestPath,
		Config: collectionNestedCfg{Group: collectionGroupCfg{Endpoints: []collectionElemCfg{{Port: 8080}}}},
	})

	group := doc.Fields[0]
	testza.AssertEqual(t, "group", group.Key)

	item := group.Fields[0].Fields[0]
	testza.AssertEqual(t, SliceItemKey, item.Key)
	testza.AssertEqual(t, "8080", item.Fields[1].Default)
	testza.AssertEqual(t, "", item.Fields[1].EnvVar)

	entry := group.Fields[1].Fields[0]
	testza.AssertEqual(t, MapKeyPlaceholder, entry.Key)
	testza.AssertEqual(t, "LAKTA_MODULES__DEMO__POLLER__<NAME>__GROUP__ROUTES__<NAME>__PORT", entry.Fields[1].EnvVar)
}

func TestSelfReferentialConfigStops(t *testing.T) {
	t.Parallel()

	doc := reflector{}.module(Entry{Path: collectionTestPath, Config: collectionTreeCfg{}})

	// a type that contains itself is documented as an opaque key, not expanded forever
	testza.AssertEqual(t, "children", doc.Fields[1].Key)
	testza.AssertEqual(t, 0, len(doc.Fields[1].Fields))
}

func TestFieldSchemaCollectionOfStruct(t *testing.T) {
	t.Parallel()

	elemFields := []FieldDoc{
		{Key: keyHost, Type: goTypeString, Required: true, Description: "host addr"},
		{Key: keyPort, Type: goTypeInt, Default: "9090"},
	}

	arr := fieldSchema(FieldDoc{
		Type:        "[]pkg.EndpointConfig",
		Description: "upstream endpoints",
		Fields:      []FieldDoc{{Key: SliceItemKey, Type: "pkg.EndpointConfig", Fields: elemFields}},
	})
	testza.AssertEqual(t, jsTypeArray, arr.Type)
	testza.AssertEqual(t, "upstream endpoints", arr.Description)
	testza.AssertNotNil(t, arr.Items)
	testza.AssertEqual(t, jsTypeObject, arr.Items.Type)
	testza.AssertEqual(t, jsTypeString, arr.Items.Properties[keyHost].Type)
	testza.AssertEqual(t, jsTypeInteger, arr.Items.Properties[keyPort].Type)
	testza.AssertEqual(t, []string{keyHost}, arr.Items.Required)
	testza.AssertEqual(t, false, arr.Items.AdditionalProperties)

	m := fieldSchema(FieldDoc{
		Type:   "map[string]pkg.EndpointConfig",
		Fields: []FieldDoc{{Key: MapKeyPlaceholder, Type: "pkg.EndpointConfig", Fields: elemFields}},
	})
	testza.AssertEqual(t, jsTypeObject, m.Type)
	// the map itself has no fixed keys: only named entries of the element shape
	testza.AssertEqual(t, 0, len(m.Properties))
	obj, ok := m.AdditionalProperties.(*Schema)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, jsTypeObject, obj.Type)
	testza.AssertEqual(t, []string{keyHost}, obj.Required)
	testza.AssertEqual(t, false, obj.AdditionalProperties)
}
