//go:build race

package resgrpc_test

// raceEnabled: allocation counts differ under the race detector.
const raceEnabled = true
