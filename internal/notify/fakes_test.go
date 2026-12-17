package notify

import (
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type fakeExternal struct {
	external.Service
}

type fakeSession struct {
	session.Service
}

type fakeLedger struct {
	ledger.Service
}
