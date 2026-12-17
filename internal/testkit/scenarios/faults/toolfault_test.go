package faults

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// toolFaultPlugin installs fault under the write-fault plugin while ignoring
// writes to the notify tables. A committed tool call wakes the notify worker,
// whose position update must not consume the fault armed for the tool call's
// own transaction.
func toolFaultPlugin(fault *dbtest.WriteFault) speeddb.Plugin {
	return speeddb.Plugin{Plugin: toolFaultGormPlugin{inner: fault.Plugin().Plugin}}
}

type toolFaultGormPlugin struct {
	inner gorm.Plugin
}

func (p toolFaultGormPlugin) Name() string {
	return p.inner.Name() + ":tool-call-only"
}

func (p toolFaultGormPlugin) Initialize(g *gorm.DB) error {
	type registration struct {
		name      string
		processor callbackProcessor
	}
	registrations := []registration{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	originals := make([]func(*gorm.DB), len(registrations))
	for i, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("faults: GORM callback %q not found", registration.name)
		}
		originals[i] = original
	}
	if err := p.inner.Initialize(g); err != nil {
		return err
	}
	for i, registration := range registrations {
		inner := registration.processor.Get(registration.name)
		original := originals[i]
		if err := registration.processor.Replace(registration.name, func(tx *gorm.DB) {
			if isNotifyTableWrite(tx) {
				original(tx)
				return
			}
			inner(tx)
		}); err != nil {
			return err
		}
	}
	return nil
}

type callbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

func isNotifyTableWrite(tx *gorm.DB) bool {
	if tx == nil || tx.Statement == nil {
		return false
	}
	table := tx.Statement.Table
	if table == "" && tx.Statement.Schema != nil {
		table = tx.Statement.Schema.Table
	}
	switch table {
	case "notifications", "notification_recipients", "notify_positions":
		return true
	}
	sql := strings.ToLower(tx.Statement.SQL.String())
	return strings.Contains(sql, "notifications") ||
		strings.Contains(sql, "notification_recipients") ||
		strings.Contains(sql, "notify_positions")
}
