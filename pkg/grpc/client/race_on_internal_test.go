//go:build race

package grpcclient

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
