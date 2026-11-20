package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var secretLikeKey = regexp.MustCompile(`secret|token|password|passwd|dsn|credential|passphrase|private`)

// Every secret-bearing config field must be tagged secret:"true", or describe
// mode would print its default into the generated docs.
func TestSecretLikeFieldsAreTagged(t *testing.T) {
	t.Parallel()

	for _, e := range defaultEntries {
		typ := reflect.TypeOf(e.Config)
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		auditSecrets(t, e.Path, typ)
	}
}

func auditSecrets(t *testing.T, path string, typ reflect.Type) {
	t.Helper()
	for f := range typ.Fields() {
		key, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
		if key == "" || key == "-" {
			continue
		}

		// describe mode prints the elements of maps and slices too
		leaf := f.Type
		for leaf.Kind() == reflect.Pointer || leaf.Kind() == reflect.Slice || leaf.Kind() == reflect.Map {
			leaf = leaf.Elem()
		}

		switch leaf.Kind() {
		case reflect.Struct:
			auditSecrets(t, path+"."+key, leaf)
		case reflect.String:
			// Keys that look secret but hold a path, URL or type name.
			notSecret := key == "token_type" || key == "token_url" || key == "client_secret_file"
			if secretLikeKey.MatchString(key) && !notSecret && f.Tag.Get("secret") != "true" {
				t.Errorf("%s.%s looks secret but has no secret:\"true\" tag", path, key)
			}
		default:
			// A secret is text: a flag or a number named like one (a
			// "private" toggle, a token timeout) holds nothing to leak.
		}
	}
}
