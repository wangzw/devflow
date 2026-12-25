//go:build race

package dbtest

// sqliteRaceFactor must not be below the measured slowdown of SQLite
// statements under the race detector.
const sqliteRaceFactor = 25
