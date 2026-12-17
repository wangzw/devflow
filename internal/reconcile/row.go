package reconcile

import (
	"encoding/json"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const (
	positionNameFlow  = "flow"
	positionNameAlive = "alive"
)

type anomalyRow struct {
	ID             AnomalyID
	ProjectID      external.ProjectID
	Kind           Kind
	Key            string
	ItemID         *int64
	Since          time.Time
	Text           string
	Tell           string
	Basis          string
	RaisedAt       *time.Time
	NotifiedAt     *time.Time
	DismissedAt    *time.Time
	DismissedBasis *string
	ClearedAt      *time.Time
}

func (anomalyRow) TableName() string {
	return "anomalies"
}

type gapRow struct {
	ID   int64
	From time.Time `gorm:"column:from"`
	To   time.Time `gorm:"column:to"`
}

func (gapRow) TableName() string {
	return "reconcile_gaps"
}

func (r gapRow) span() ledger.Span {
	return ledger.Span{From: r.From, To: r.To}
}

type positionRow struct {
	Name      string
	ProjectID external.ProjectID `gorm:"column:project_id"`
	Seq       int64
	At        *time.Time
}

func (positionRow) TableName() string {
	return "reconcile_positions"
}

type storedBasis struct {
	Basis string   `json:"basis"`
	Tips  []string `json:"tips"`
}

func encodeTell(tell []rules.Role) (string, error) {
	if tell == nil {
		tell = []rules.Role{}
	}
	raw, err := json.Marshal(tell)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeTell(raw string) ([]rules.Role, error) {
	var tell []rules.Role
	if err := json.Unmarshal([]byte(raw), &tell); err != nil {
		return nil, err
	}
	if tell == nil {
		tell = []rules.Role{}
	}
	return tell, nil
}

func encodeBasis(basis string, tips []string) (string, error) {
	if tips == nil {
		tips = []string{}
	}
	raw, err := json.Marshal(storedBasis{Basis: basis, Tips: tips})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeBasis(raw string) (storedBasis, error) {
	var basis storedBasis
	if err := json.Unmarshal([]byte(raw), &basis); err != nil {
		return storedBasis{}, err
	}
	if basis.Tips == nil {
		basis.Tips = []string{}
	}
	return basis, nil
}

func itemIDPointer(id ledger.ItemID) *int64 {
	if id == 0 {
		return nil
	}
	value := int64(id)
	return &value
}

func (r anomalyRow) itemID() ledger.ItemID {
	if r.ItemID == nil {
		return 0
	}
	return ledger.ItemID(*r.ItemID)
}

func (r anomalyRow) candidate() (candidate, error) {
	tell, err := decodeTell(r.Tell)
	if err != nil {
		return candidate{}, err
	}
	basis, err := decodeBasis(r.Basis)
	if err != nil {
		return candidate{}, err
	}
	return candidate{
		candidateKey: candidateKey{Kind: r.Kind, Key: r.Key},
		Project:      r.ProjectID,
		Item:         r.itemID(),
		Tell:         tell,
		Basis:        basis.Basis,
		Tips:         basis.Tips,
		Text:         r.Text,
	}, nil
}

func (r anomalyRow) anomaly() Anomaly {
	var item *ledger.ItemID
	if r.ItemID != nil {
		id := ledger.ItemID(*r.ItemID)
		item = &id
	}
	return Anomaly{
		ID:      r.ID,
		Project: r.ProjectID,
		Kind:    r.Kind,
		Item:    item,
		Text:    r.Text,
		Since:   r.Since,
	}
}

func (r anomalyRow) dismissedBasisValue() (*storedBasis, error) {
	if r.DismissedBasis == nil {
		return nil, nil
	}
	basis, err := decodeBasis(*r.DismissedBasis)
	if err != nil {
		return nil, err
	}
	return &basis, nil
}
