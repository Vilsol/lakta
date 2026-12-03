//go:build race

package connectclient

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
