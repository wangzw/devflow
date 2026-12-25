package dbtest

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core/coretest"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
)

const slowStatementBase = 200 * time.Millisecond

// SlowStatementThreshold returns the slow-statement threshold test assemblies
// give speed: 200ms, multiplied by 25 in a -race build and by GATE_TIME_SCALE
// through coretest.Declared. Without -race and GATE_TIME_SCALE it is speed's
// default. It panics when called outside a running test or benchmark, such as
// from a package-level variable, init or TestMain before m.Run, or when
// GATE_TIME_SCALE is invalid.
func SlowStatementThreshold() time.Duration {
	return coretest.Declared(slowStatementBase) * sqliteRaceFactor
}

// SlowStatementDefaults returns a speed defaults document that sets
// db.sqlite.slow-statement-threshold to SlowStatementThreshold. It is for
// services whose configuration production code generates and that are started
// through host.Start: attach it to the resources of one of the caller's
// modules. A run can carry only one defaults document. Like
// SlowStatementThreshold, it must be called while a test or benchmark runs.
func SlowStatementDefaults() config.Defaults {
	section := map[string]any{speeddb.SlowStatementThresholdKey: SlowStatementThreshold().String()}
	var document any = section
	names := strings.Split(sqlite.ConfigNamespace, ".")
	for i := len(names) - 1; i >= 0; i-- {
		document = map[string]any{names[i]: document}
	}
	data, err := json.Marshal(document)
	if err != nil {
		panic("dbtest: encoding the slow-statement defaults: " + err.Error())
	}
	return slowStatementDefaults{data: data}
}

type slowStatementDefaults struct{ data []byte }

func (slowStatementDefaults) Format() string { return "json" }

func (d slowStatementDefaults) Data() []byte { return d.data }
