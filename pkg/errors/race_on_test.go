//go:build race

package errors_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
