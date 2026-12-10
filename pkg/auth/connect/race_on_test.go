//go:build race

package authconnect_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
