//go:build race

package bus_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
