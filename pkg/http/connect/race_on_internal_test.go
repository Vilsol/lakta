//go:build race

package connect

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
