//go:build race

package httpclient

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
