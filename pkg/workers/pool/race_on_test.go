//go:build race

package pool_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
