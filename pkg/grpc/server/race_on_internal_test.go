//go:build race

package grpcserver

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
