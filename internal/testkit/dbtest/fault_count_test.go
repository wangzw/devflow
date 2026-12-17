package dbtest_test

import (
	"errors"
	"fmt"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type softItem struct {
	ID        int64 `gorm:"primaryKey"`
	Name      string
	DeletedAt gorm.DeletedAt
}

func (softItem) TableName() string { return "soft_items" }

func setupCountSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	faultCreateSchema(t, db)
}

func setupCountBase(t *testing.T, db *gorm.DB) {
	t.Helper()
	faultCreateSchema(t, db)
	if err := db.Exec("INSERT INTO items(id, name, qty) VALUES (?, ?, ?)", 1, "seed", 1).Error; err != nil {
		t.Fatalf("seed item: %v", err)
	}
}

func setupCountSoft(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec(`CREATE TABLE soft_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, deleted_at DATETIME)`).Error; err != nil {
		t.Fatalf("create soft_items: %v", err)
	}
	if err := db.Exec(`INSERT INTO soft_items(id, name) VALUES (1, 'seed')`).Error; err != nil {
		t.Fatalf("seed soft_items: %v", err)
	}
}

// TestWriteFaultCountsEachWriteExactlyOnce checks that each supported write
// form fails on exactly its kth write statement and does not fire on k+1.
func TestWriteFaultCountsEachWriteExactlyOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		setup  func(*testing.T, *gorm.DB)
		run    func(*gorm.DB) error
		writes int
	}{
		{
			name:  "single create",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				return db.Create(&faultItem{Name: "one", Qty: 1}).Error
			},
			writes: 1,
		},
		{
			name:  "batch create",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				return db.Create(&[]faultItem{{Name: "a", Qty: 1}, {Name: "b", Qty: 2}, {Name: "c", Qty: 3}}).Error
			},
			writes: 1,
		},
		{
			name:  "create in batches",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				return db.CreateInBatches([]faultItem{{Name: "a", Qty: 1}, {Name: "b", Qty: 2}, {Name: "c", Qty: 3}}, 2).Error
			},
			writes: 2,
		},
		{
			name:  "save existing row",
			setup: setupCountBase,
			run: func(db *gorm.DB) error {
				return db.Save(&faultItem{ID: 1, Name: "saved", Qty: 5}).Error
			},
			writes: 1,
		},
		{
			name:  "save missing row",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				return db.Save(&faultItem{ID: 7, Name: "new", Qty: 5}).Error
			},
			writes: 2,
		},
		{
			name:  "update",
			setup: setupCountBase,
			run: func(db *gorm.DB) error {
				return db.Model(&faultItem{}).Where("id = ?", 1).Update("qty", 2).Error
			},
			writes: 1,
		},
		{
			name:  "update column",
			setup: setupCountBase,
			run: func(db *gorm.DB) error {
				return db.Model(&faultItem{}).Where("id = ?", 1).UpdateColumn("qty", 9).Error
			},
			writes: 1,
		},
		{
			name:  "delete",
			setup: setupCountBase,
			run: func(db *gorm.DB) error {
				return db.Where("id = ?", 1).Delete(&faultItem{}).Error
			},
			writes: 1,
		},
		{
			name:  "soft delete",
			setup: setupCountSoft,
			run: func(db *gorm.DB) error {
				return db.Where("id = ?", 1).Delete(&softItem{}).Error
			},
			writes: 1,
		},
		{
			name:  "create with associations",
			setup: createReviewAssociationSchema,
			run: func(db *gorm.DB) error {
				return db.Create(&reviewParent{
					Name:     "parent",
					Owner:    reviewOwner{Name: "owner"},
					Children: []reviewChild{{Name: "child-1"}, {Name: "child-2"}},
				}).Error
			},
			writes: 3,
		},
		{
			name:  "on conflict",
			setup: setupCountBase,
			run: func(db *gorm.DB) error {
				return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&faultItem{ID: 1, Name: "conflict", Qty: 9}).Error
			},
			writes: 1,
		},
		{
			name:  "clauses returning",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				return db.Clauses(clause.Returning{Columns: []clause.Column{{Name: "id"}}}).Create(&faultItem{Name: "returning", Qty: 2}).Error
			},
			writes: 1,
		},
		{
			name:  "raw scan returning",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				var id int64
				return db.Raw("INSERT INTO items(name, qty) VALUES (?, ?) RETURNING id", "raw-scan", 1).Scan(&id).Error
			},
			writes: 1,
		},
		{
			name:  "raw find returning",
			setup: setupCountBase,
			run: func(db *gorm.DB) error {
				var rows []faultItem
				return db.Raw("UPDATE items SET qty = qty + 1 WHERE id = ? RETURNING *", 1).Find(&rows).Error
			},
			writes: 1,
		},
		{
			name:  "nested transaction savepoints",
			setup: setupCountSchema,
			run: func(db *gorm.DB) error {
				return db.Transaction(func(tx *gorm.DB) error {
					if err := tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "outer", 1).Error; err != nil {
						return err
					}
					return tx.Transaction(func(nested *gorm.DB) error {
						return nested.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "inner", 2).Error
					})
				})
			},
			writes: 2,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := func(arm int) (bool, error) {
				f := dbtest.NewWriteFault()
				db := faultOpenDB(t, f)
				tc.setup(t, db)
				f.Arm(arm)
				err := tc.run(db)
				return f.Fired(), err
			}

			t.Run(fmt.Sprintf("arm %d fires", tc.writes), func(t *testing.T) {
				t.Parallel()
				fired, err := run(tc.writes)
				if !errors.Is(err, dbtest.ErrInjected) {
					t.Fatalf("arm(%d): err = %v, want ErrInjected", tc.writes, err)
				}
				if !fired {
					t.Fatalf("arm(%d): Fired() is false", tc.writes)
				}
			})
			t.Run(fmt.Sprintf("arm %d does not fire", tc.writes+1), func(t *testing.T) {
				t.Parallel()
				fired, err := run(tc.writes + 1)
				if err != nil {
					t.Fatalf("arm(%d): err = %v, want nil", tc.writes+1, err)
				}
				if fired {
					t.Fatalf("arm(%d): Fired() is true", tc.writes+1)
				}
			})
		})
	}
}
