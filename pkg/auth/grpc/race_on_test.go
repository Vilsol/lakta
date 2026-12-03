//go:build race

package authgrpc_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
