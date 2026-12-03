//go:build race

package authfiber_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
