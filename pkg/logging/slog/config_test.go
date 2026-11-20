package slog

import (
	"log/slog"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
)

func TestParseLevel_AllVariants(t *testing.T) {
	t.Parallel()

	cases := []struct {
		input string
		want  slog.Level
	}{
		{levelDebug, slog.LevelDebug},
		{levelInfo, slog.LevelInfo},
		{levelWarn, slog.LevelWarn},
		{levelWarning, slog.LevelWarn},
		{levelError, slog.LevelError},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			t.Parallel()
			got, err := parseLevel(tc.input)
			testza.AssertNoError(t, err)
			testza.AssertEqual(t, tc.want, got)
		})
	}
}

func TestParseLevel_UnknownIsAnError(t *testing.T) {
	t.Parallel()

	for _, input := range []string{levelUnknown, ""} {
		_, err := parseLevel(input)
		testza.AssertNotNil(t, err, input)
	}
}

func TestParseLevel_AcceptsAnyCase(t *testing.T) {
	t.Parallel()

	got, err := parseLevel("DEBUG")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, slog.LevelDebug, got)
}

func TestConfig_ParseLevel_UnknownKeepsParsedLevel(t *testing.T) {
	t.Parallel()

	c := NewDefaultConfig()
	c.Level = levelError
	testza.AssertNoError(t, c.ParseLevel())

	c.Level = levelUnknown
	testza.AssertNotNil(t, c.ParseLevel())
	testza.AssertEqual(t, slog.LevelError, c.levelParsed)
}

func TestConfig_ParseLevels_UnknownNamesThePackage(t *testing.T) {
	t.Parallel()

	c := NewDefaultConfig()
	c.Levels = map[string]string{"pkg/qux": levelUnknown}

	err := c.ParseLevels()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "levels.pkg/qux")
	testza.AssertNil(t, c.levelsParsed)
}

func TestConfig_ParseLevels_NonEmpty(t *testing.T) {
	t.Parallel()

	c := NewDefaultConfig()
	c.Levels = map[string]string{
		"pkg/foo": levelWarn,
		"pkg/bar": levelError,
		"pkg/baz": levelDebug,
	}
	testza.AssertNoError(t, c.ParseLevels())

	testza.AssertEqual(t, slog.LevelWarn, c.levelsParsed["pkg/foo"])
	testza.AssertEqual(t, slog.LevelError, c.levelsParsed["pkg/bar"])
	testza.AssertEqual(t, slog.LevelDebug, c.levelsParsed["pkg/baz"])
}

func TestConfig_ParseLevels_Empty(t *testing.T) {
	t.Parallel()

	c := NewDefaultConfig()
	testza.AssertNoError(t, c.ParseLevels()) // no-op when Levels is empty
	testza.AssertNil(t, c.levelsParsed)
}

func TestConfig_WithOptions(t *testing.T) {
	t.Parallel()

	c := NewConfig(
		WithName("mylogger"),
		func(c *Config) {
			c.Level = levelWarn
			c.Levels = map[string]string{"pkg/x": levelDebug}
		},
	)

	testza.AssertEqual(t, "mylogger", c.Name)
	testza.AssertEqual(t, levelWarn, c.Level)
	testza.AssertEqual(t, levelDebug, c.Levels["pkg/x"])
}

func TestConfig_NewDefaultConfig(t *testing.T) {
	t.Parallel()

	c := NewDefaultConfig()
	testza.AssertEqual(t, config.DefaultInstanceName, c.Name)
	testza.AssertEqual(t, levelInfo, c.Level)
	testza.AssertTrue(t, c.Global)
	testza.AssertEqual(t, time.RFC3339, c.TimeFormat)
}
