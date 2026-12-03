//go:build race

package fiberserver

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
