package ledger

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type ibTestSnapshot struct {
	Items   []ItemID          `json:"items"`
	Unknown string            `json:"unknown"`
	At      time.Time         `json:"at"`
	By      session.SessionID `json:"by"`
}

func ibTestCreateItem(kind, title string, fields map[string]any) map[string]any {
	item := map[string]any{"kind": kind, "title": title}
	for key, value := range fields {
		item[key] = value
	}
	return item
}

func ibTestCreateBody(items ...map[string]any) map[string]any {
	return map[string]any{"items": items}
}

func ibTestSnapshotRaw(t *testing.T, raw json.RawMessage) (ibTestSnapshot, map[string]json.RawMessage) {
	t.Helper()
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		t.Fatalf("snapshot is null, want object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decoding snapshot %s: %v", raw, err)
	}
	if got, want := historyObjectKeys(t, raw), []string{"at", "by", "items", "unknown"}; !slices.Equal(got, want) {
		t.Errorf("snapshot keys = %v, want %v", got, want)
	}
	if got := string(bytes.TrimSpace(fields["items"])); got == "null" {
		t.Errorf("snapshot items = null, want array")
	}
	var snapshot ibTestSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("decoding snapshot %s: %v", raw, err)
	}
	if snapshot.Items == nil {
		t.Errorf("snapshot items = nil, want non-nil slice")
	}
	return snapshot, fields
}

func ibTestRequireSnapshot(t *testing.T, label string, raw json.RawMessage, want ibTestSnapshot) {
	t.Helper()
	got, _ := ibTestSnapshotRaw(t, raw)
	if !reflect.DeepEqual(got.Items, want.Items) || got.Unknown != want.Unknown ||
		!got.At.Equal(want.At) || got.By != want.By {
		t.Errorf("%s = %+v, want %+v", label, got, want)
	}
}

func ibTestRequireNull(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		t.Errorf("%s = %s, want null", label, raw)
	}
}

func ibTestCreatedChange(t *testing.T, e *createEnv, item ItemID) Change {
	t.Helper()
	for _, change := range e.changes() {
		if change.Kind == ChangeEvent && change.Item == item {
			return change
		}
	}
	t.Fatalf("no event change for item %d", item)
	return Change{}
}

func ibTestRequireOrigin(t *testing.T, f *fixture, item ItemID, want DefectOrigin) {
	t.Helper()
	got := ibTestReadOrigin(t, f.svc, f.db, item)
	want.Item = item
	if !ibTestOriginEqual(got, want) {
		t.Errorf("origin of item %d = %+v, want %+v", item, got, want)
	}
}

// TestIntroducedByCreateRegistration checks creating units with introduced_by
// units across projects and with an unknown reason stores both origins.
func TestIntroducedByCreateRegistration(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	other := e.f.external.addProject("example/lib")
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	unit8 := createSeedItem(t, e.f, itemRow{ProjectID: other, Kind: KindUnit, Title: "Unit 8", Issue: createInt(8)})
	at := e.f.clock.Now()

	out, _ := e.ok("architect", ibTestCreateBody(
		ibTestCreateItem("unit", "Unit 70", map[string]any{
			"issue":         70,
			"introduced_by": map[string]any{"items": []string{"#15", "example/lib#8"}},
		}),
		ibTestCreateItem("unit", "Unit 71", map[string]any{
			"issue":         71,
			"introduced_by": map[string]any{"unknown": "日志不全"},
		}),
	))
	id70, id71 := out.Items[0].ID, out.Items[1].ID
	wantItems := []ItemID{unit15, unit8}
	sort.Slice(wantItems, func(i, j int) bool { return wantItems[i] < wantItems[j] })
	ibTestRequireOrigin(t, e.f, id70, DefectOrigin{
		Items: wantItems, Unknown: "", At: at, By: e.architect,
	})
	ibTestRequireOrigin(t, e.f, id71, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: at, By: e.architect,
	})
}

// TestIntroducedByCreateValidation checks invalid introduced_by writes are
// rejected on create with the right code and detail and leave the ledger unchanged.
func TestIntroducedByCreateValidation(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	other := e.f.external.addProject("example/lib")
	createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Existing unit", Issue: createInt(15)})
	createSeedItem(t, e.f, itemRow{ProjectID: other, Kind: KindUnit, Title: "Other unit", Issue: createInt(8)})
	task := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindTask, Title: "Existing task", Issue: createInt(9)})
	createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Parent unit", Issue: createInt(16)})

	cases := []struct {
		name    string
		items   []map[string]any
		want    apperr.Code
		details []string
	}{
		{
			name: "task owner",
			items: []map[string]any{ibTestCreateItem("task", "New task", map[string]any{
				"issue": 10, "introduced_by": map[string]any{"items": []string{"#15"}},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by", "unit", "New task"},
		},
		{
			name: "work item owner",
			items: []map[string]any{ibTestCreateItem("work-item", "New work", map[string]any{
				"parent": "#16", "introduced_by": map[string]any{"unknown": "日志不全"},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by", "unit", "New work"},
		},
		{
			name: "non-unit target by issue",
			items: []map[string]any{ibTestCreateItem("unit", "Owner", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"#9"}},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by.items[0]", "not a unit", "Existing task"},
		},
		{
			name: "non-unit target by ID",
			items: []map[string]any{ibTestCreateItem("unit", "Owner", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{strconv.Itoa(int(task))}},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by.items[0]", "not a unit"},
		},
		{
			name: "self by issue",
			items: []map[string]any{ibTestCreateItem("unit", "Self unit", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"#70"}},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by.items[0]", "itself"},
		},
		{
			name: "both items and unknown",
			items: []map[string]any{ibTestCreateItem("unit", "Both", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"#15"}, "unknown": "日志不全"},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by", "both"},
		},
		{
			name: "neither empty object",
			items: []map[string]any{ibTestCreateItem("unit", "Neither", map[string]any{
				"issue": 70, "introduced_by": map[string]any{},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by", "items", "unknown"},
		},
		{
			name: "neither whitespace unknown",
			items: []map[string]any{ibTestCreateItem("unit", "Neither", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"unknown": " \t\n "},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by", "items", "unknown"},
		},
		{
			name: "missing item",
			items: []map[string]any{ibTestCreateItem("unit", "Owner", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"#15", "999999"}},
			})},
			want:    apperr.NotFound,
			details: []string{"item 1", "items[0]", "introduced_by.items[1]", "999999"},
		},
		{
			name: "missing issue",
			items: []map[string]any{ibTestCreateItem("unit", "Owner", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"#999"}},
			})},
			want:    apperr.NotRecorded,
			details: []string{"item 1", "items[0]", "introduced_by.items[0]", "#999"},
		},
		{
			name: "unknown project",
			items: []map[string]any{ibTestCreateItem("unit", "Owner", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"missing/lib#1"}},
			})},
			want:    apperr.UnknownProject,
			details: []string{"item 1", "items[0]", "introduced_by.items[0]", "missing/lib"},
		},
		{
			name: "malformed reference",
			items: []map[string]any{ibTestCreateItem("unit", "Owner", map[string]any{
				"issue": 70, "introduced_by": map[string]any{"items": []string{"not-a-ref"}},
			})},
			want:    apperr.InvalidArgument,
			details: []string{"item 1", "items[0]", "introduced_by.items[0]", "item reference"},
		},
		{
			name: "second batch item invalid",
			items: []map[string]any{
				ibTestCreateItem("unit", "First", map[string]any{
					"issue": 70, "introduced_by": map[string]any{"items": []string{"#15"}},
				}),
				ibTestCreateItem("unit", "Second", map[string]any{
					"issue": 71, "introduced_by": map[string]any{"items": []string{strconv.Itoa(int(task))}},
				}),
			},
			want:    apperr.InvalidArgument,
			details: []string{"item 2", "items[1]", "introduced_by.items[0]", "not a unit"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := dbtest.Dump(t, e.f.db)
			detail := e.fail("architect", ibTestCreateBody(tc.items...), tc.want)
			for _, part := range tc.details {
				if !strings.Contains(detail, part) {
					t.Errorf("detail = %q, does not contain %q", detail, part)
				}
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Errorf("failed create changed the database")
			}
		})
	}

	t.Run("unchanged database", func(t *testing.T) {
		before := dbtest.Dump(t, e.f.db)
		res := e.call("architect", ibTestCreateBody(ibTestCreateItem("unit", "Rejected", map[string]any{
			"issue": 72, "introduced_by": map[string]any{"items": []string{"#15", "999999"}},
		})))
		if res.Status == http.StatusOK || res.Code != apperr.NotFound {
			t.Fatalf("create status = %d code = %q body = %s, want not-found", res.Status, res.Code, res.Body)
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("failed create changed the database")
		}
	})

	t.Run("nested unknown field", func(t *testing.T) {
		before := dbtest.Dump(t, e.f.db)
		res := e.call("architect", json.RawMessage(
			`{"items":[{"kind":"unit","title":"u","issue":72,"introduced_by":{"items":["#15"],"extra":true}}]}`))
		if res.Status != http.StatusBadRequest || res.Code != apperr.InvalidArgument {
			t.Fatalf("nested unknown field status = %d code = %q body = %s, want 400 invalid-argument",
				res.Status, res.Code, res.Body)
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("nested unknown field changed the database")
		}
	})
}

// TestIntroducedByCreateExternalUnavailable checks creating with introduced_by
// succeeds when GitHub and git callbacks are unavailable and never calls them.
func TestIntroducedByCreateExternalUnavailable(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	calls := ibTestFailExternalSystems(e.f)

	out, _ := e.ok("architect", ibTestCreateBody(ibTestCreateItem("unit", "Unit 82", map[string]any{
		"issue": 82, "introduced_by": map[string]any{"items": []string{"#15"}},
	})))
	ibTestRequireOrigin(t, e.f, out.Items[0].ID, DefectOrigin{
		Items: []ItemID{unit15}, Unknown: "", At: e.f.clock.Now(), By: e.architect,
	})
	ibTestCheckNoExternalSystemCalls(t, e.f, calls)
}

// TestIntroducedByCreateBatchReferences checks same-batch references in either
// order, cross-project and ended units all resolve and are stored.
func TestIntroducedByCreateBatchReferences(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	other := e.f.external.addProject("example/lib")
	existing15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	cross8 := createSeedItem(t, e.f, itemRow{ProjectID: other, Kind: KindUnit, Title: "Unit 8", Issue: createInt(8)})
	ended20 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Ended unit", Issue: createInt(20)})
	e.f.event(t, "architect", newEvent{Item: ended20, Event: EventCompleted})
	if !e.item(ended20).Ended {
		t.Fatal("seeded unit did not end")
	}
	at := e.f.clock.Now()

	out, _ := e.ok("architect", ibTestCreateBody(
		ibTestCreateItem("unit", "Unit 41", map[string]any{
			"issue": 41, "introduced_by": map[string]any{"items": []string{"#42"}},
		}),
		ibTestCreateItem("unit", "Unit 42", map[string]any{
			"issue": 42, "introduced_by": map[string]any{"items": []string{"example/app#43", "#41"}},
		}),
		ibTestCreateItem("unit", "Unit 43", map[string]any{
			"issue": 43, "introduced_by": map[string]any{"items": []string{
				"example/lib#8", strconv.Itoa(int(ended20)), "#15",
			}},
		}),
	))
	id41, id42, id43 := out.Items[0].ID, out.Items[1].ID, out.Items[2].ID
	ibTestRequireOrigin(t, e.f, id41, DefectOrigin{Items: []ItemID{id42}, At: at, By: e.architect})
	want42 := []ItemID{id41, id43}
	sort.Slice(want42, func(i, j int) bool { return want42[i] < want42[j] })
	ibTestRequireOrigin(t, e.f, id42, DefectOrigin{Items: want42, At: at, By: e.architect})
	want43 := []ItemID{existing15, cross8, ended20}
	sort.Slice(want43, func(i, j int) bool { return want43[i] < want43[j] })
	ibTestRequireOrigin(t, e.f, id43, DefectOrigin{Items: want43, At: at, By: e.architect})
}

// TestIntroducedByCreateDuplicates checks a duplicate creates no origin writes
// while still validating introduced_by, and new items in the same batch register origins.
func TestIntroducedByCreateDuplicates(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	other := e.f.external.addProject("example/lib")
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	unit16 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 16", Issue: createInt(16)})
	unit8 := createSeedItem(t, e.f, itemRow{ProjectID: other, Kind: KindUnit, Title: "Unit 8", Issue: createInt(8)})
	task := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindTask, Title: "Task 9", Issue: createInt(9)})
	first := ibTestCreateBody(ibTestCreateItem("unit", "Unit 70", map[string]any{
		"issue": 70, "introduced_by": map[string]any{"items": []string{"#15"}},
	}))
	out, _ := e.ok("architect", first)
	id70 := out.Items[0].ID
	atFirst := e.f.clock.Now()
	ibTestRequireOrigin(t, e.f, id70, DefectOrigin{Items: []ItemID{unit15}, At: atFirst, By: e.architect})
	seqAfterFirst := e.lastSeq()
	changesAfterFirst := len(e.changes())
	dumpAfterFirst := dbtest.Dump(t, e.f.db)

	e.f.clock.Advance(time.Hour)
	out, _ = e.ok("architect", ibTestCreateBody(ibTestCreateItem("unit", "Unit 70", map[string]any{
		"issue": 70, "introduced_by": map[string]any{"items": []string{"#16"}},
	})))
	if !out.Items[0].Duplicate || out.Items[0].ID != id70 {
		t.Fatalf("duplicate response = %+v, want duplicate of %d", out.Items[0], id70)
	}
	if got := e.lastSeq(); got != seqAfterFirst {
		t.Errorf("duplicate create last sequence = %d, want %d", got, seqAfterFirst)
	}
	if got := len(e.changes()); got != changesAfterFirst {
		t.Errorf("duplicate create changes = %d, want %d", got, changesAfterFirst)
	}
	if got := dbtest.Dump(t, e.f.db); got != dumpAfterFirst {
		t.Errorf("duplicate create changed the database")
	}
	ibTestRequireOrigin(t, e.f, id70, DefectOrigin{Items: []ItemID{unit15}, At: atFirst, By: e.architect})

	before := dbtest.Dump(t, e.f.db)
	detail := e.fail("architect", ibTestCreateBody(ibTestCreateItem("unit", "Unit 70", map[string]any{
		"issue": 70, "introduced_by": map[string]any{"items": []string{"#70"}},
	})), apperr.InvalidArgument)
	for _, part := range []string{"item 1", "items[0]", "introduced_by.items[0]", "itself"} {
		if !strings.Contains(detail, part) {
			t.Errorf("duplicate self detail = %q, does not contain %q", detail, part)
		}
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("invalid duplicate create changed the database")
	}

	before = dbtest.Dump(t, e.f.db)
	detail = e.fail("architect", ibTestCreateBody(ibTestCreateItem("unit", "Unit 70", map[string]any{
		"issue": 70, "introduced_by": map[string]any{"items": []string{strconv.Itoa(int(task))}},
	})), apperr.InvalidArgument)
	if !strings.Contains(detail, "not a unit") {
		t.Errorf("duplicate non-unit detail = %q, want not a unit", detail)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("invalid duplicate non-unit create changed the database")
	}
	_ = unit8

	e.f.clock.Advance(time.Hour)
	atPartial := e.f.clock.Now()
	partial, _ := e.ok("architect", ibTestCreateBody(
		ibTestCreateItem("unit", "Unit 70", map[string]any{
			"issue": 70, "introduced_by": map[string]any{"items": []string{"#16"}},
		}),
		ibTestCreateItem("unit", "Unit 72", map[string]any{
			"issue": 72, "introduced_by": map[string]any{"items": []string{"#16", "example/lib#8"}},
		}),
	))
	if !partial.Items[0].Duplicate || partial.Items[0].ID != id70 {
		t.Errorf("partial duplicate = %+v, want duplicate of %d", partial.Items[0], id70)
	}
	if partial.Items[1].Duplicate {
		t.Errorf("partial new item marked duplicate")
	}
	id72 := partial.Items[1].ID
	want72 := []ItemID{unit16, unit8}
	sort.Slice(want72, func(i, j int) bool { return want72[i] < want72[j] })
	ibTestRequireOrigin(t, e.f, id72, DefectOrigin{Items: want72, At: atPartial, By: e.architect})
	ibTestRequireOrigin(t, e.f, id70, DefectOrigin{Items: []ItemID{unit15}, At: atFirst, By: e.architect})
}

// TestIntroducedByCreateDuplicateWithoutOrigin checks a duplicate create with
// introduced_by validates but writes nothing when the original unit has no origin.
func TestIntroducedByCreateDuplicateWithoutOrigin(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	original, _ := e.ok("architect", ibTestCreateBody(ibTestCreateItem("unit", "Unit 70", map[string]any{"issue": 70})))
	id70 := original.Items[0].ID
	countOrigins := func() (int64, int64) {
		t.Helper()
		var origins, units int64
		if err := e.f.db.Model(&defectOriginRow{}).Count(&origins).Error; err != nil {
			t.Fatalf("counting origin rows: %v", err)
		}
		if err := e.f.db.Model(&defectOriginUnitRow{}).Count(&units).Error; err != nil {
			t.Fatalf("counting origin unit rows: %v", err)
		}
		return origins, units
	}
	if origins, units := countOrigins(); origins != 0 || units != 0 {
		t.Fatalf("original unit has %d origin rows and %d origin unit rows, want none", origins, units)
	}
	seqBefore := e.lastSeq()
	changesBefore := len(e.changes())
	dumpBefore := dbtest.Dump(t, e.f.db)

	e.f.clock.Advance(time.Hour)
	duplicate, _ := e.ok("architect", ibTestCreateBody(ibTestCreateItem("unit", "Unit 70", map[string]any{
		"issue": 70, "introduced_by": map[string]any{"items": []string{strconv.Itoa(int(unit15))}},
	})))
	if !duplicate.Items[0].Duplicate || duplicate.Items[0].ID != id70 {
		t.Fatalf("duplicate response = %+v, want duplicate of %d", duplicate.Items[0], id70)
	}
	if got := e.lastSeq(); got != seqBefore {
		t.Errorf("duplicate create last sequence = %d, want %d", got, seqBefore)
	}
	if got := len(e.changes()); got != changesBefore {
		t.Errorf("duplicate create changes = %d, want %d", got, changesBefore)
	}
	if got := dbtest.Dump(t, e.f.db); got != dumpBefore {
		t.Errorf("duplicate create changed the database")
	}
	if origins, units := countOrigins(); origins != 0 || units != 0 {
		t.Errorf("duplicate create wrote %d origin rows and %d origin unit rows, want none", origins, units)
	}
}

// TestIntroducedByCreateRollback checks an invalid later item or a later cycle
// leaves no item, origin, event or change rows from the batch.
func TestIntroducedByCreateRollback(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	unit16 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 16", Issue: createInt(16)})

	before := dbtest.Dump(t, e.f.db)
	detail := e.fail("architect", ibTestCreateBody(
		ibTestCreateItem("unit", "First", map[string]any{
			"issue": 70, "introduced_by": map[string]any{"items": []string{"#15"}},
		}),
		ibTestCreateItem("unit", "Second", map[string]any{
			"issue": 71, "introduced_by": map[string]any{},
		}),
	), apperr.InvalidArgument)
	if !strings.Contains(detail, "item 2") || !strings.Contains(detail, "items[1]") {
		t.Errorf("detail = %q, want second batch item named", detail)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("invalid later item left content")
	}
	if rows := createItemRows(t, e.f); len(rows) != 2 {
		t.Errorf("item rows after failed batch = %d, want 2 seeded rows", len(rows))
	}
	var originCount, unitCount int64
	if err := e.f.db.Model(&defectOriginRow{}).Count(&originCount).Error; err != nil {
		t.Fatalf("counting origins: %v", err)
	}
	if err := e.f.db.Model(&defectOriginUnitRow{}).Count(&unitCount).Error; err != nil {
		t.Fatalf("counting origin units: %v", err)
	}
	if originCount != 0 || unitCount != 0 {
		t.Errorf("failed batch left %d origin rows and %d origin unit rows", originCount, unitCount)
	}

	before = dbtest.Dump(t, e.f.db)
	e.fail("architect", ibTestCreateBody(
		ibTestCreateItem("unit", "Cycle A", map[string]any{
			"issue": 73, "introduced_by": map[string]any{"items": []string{"#15"}},
			"depends_on": []map[string]any{{
				"on": "#74", "until": "started", "blocks": "start", "reason": "wait B",
			}},
		}),
		ibTestCreateItem("unit", "Cycle B", map[string]any{
			"issue": 74, "introduced_by": map[string]any{"items": []string{"#16"}},
			"depends_on": []map[string]any{{
				"on": "#73", "until": "started", "blocks": "start", "reason": "wait A",
			}},
		}),
	), apperr.DependencyCycle)
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("cycle batch left content including origins")
	}
	if err := e.f.db.Model(&defectOriginRow{}).Count(&originCount).Error; err != nil {
		t.Fatalf("counting origins after cycle: %v", err)
	}
	if err := e.f.db.Model(&defectOriginUnitRow{}).Count(&unitCount).Error; err != nil {
		t.Fatalf("counting origin units after cycle: %v", err)
	}
	if originCount != 0 || unitCount != 0 {
		t.Errorf("cycle batch left %d origin rows and %d origin unit rows", originCount, unitCount)
	}
	if changes := e.changes(); len(changes) != 0 {
		t.Errorf("failed batches wrote changes: %+v", changes)
	}
	_ = unit15
	_ = unit16
}

// TestIntroducedByCreateFailEachWrite checks failing any write statement in a
// create with origins rolls the whole batch back and a retry stores everything.
func TestIntroducedByCreateFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	input := ibTestCreateBody(
		ibTestCreateItem("unit", "Unit", map[string]any{
			"issue":         11,
			"introduced_by": map[string]any{"items": []string{"#15"}},
			"depends_on": []map[string]any{{
				"on": "#12", "until": "completed", "blocks": "start", "reason": "wait for task",
			}},
		}),
		ibTestCreateItem("task", "Task", map[string]any{"issue": 12}),
		ibTestCreateItem("unit", "Unknown unit", map[string]any{
			"introduced_by": map[string]any{"unknown": "日志不全"},
		}),
	)
	var created createWireOutput
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.call("architect", input)
		if res.Status != http.StatusOK {
			return &apperr.Error{Code: apperr.InvalidArgument, Detail: string(res.Body)}
		}
		if err := json.Unmarshal(res.Body, &created); err != nil {
			return err
		}
		return nil
	})
	if len(created.Items) != 3 {
		t.Fatalf("created %d items, want 3", len(created.Items))
	}
	at := e.f.clock.Now()
	ibTestRequireOrigin(t, e.f, created.Items[0].ID, DefectOrigin{
		Items: []ItemID{unit15}, At: at, By: e.architect,
	})
	ibTestRequireOrigin(t, e.f, created.Items[2].ID, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: at, By: e.architect,
	})
	if rows := createItemRows(t, e.f); len(rows) != 4 {
		t.Errorf("item rows after FailEachWrite = %d, want 4", len(rows))
	}
	if changes := e.changes(); len(changes) != 3 {
		t.Errorf("changes after FailEachWrite = %d, want 3: %+v", len(changes), changes)
	}
}

// TestIntroducedByCreateCreatedSnapshot checks created event data carries the
// exact item keys and introduced_by snapshot matching the stored origin.
func TestIntroducedByCreateCreatedSnapshot(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	other := e.f.external.addProject("example/lib")
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	unit8 := createSeedItem(t, e.f, itemRow{ProjectID: other, Kind: KindUnit, Title: "Unit 8", Issue: createInt(8)})
	at := e.f.clock.Now()

	out, _ := e.ok("architect", ibTestCreateBody(
		ibTestCreateItem("unit", "Unit 41", map[string]any{
			"issue": 41, "introduced_by": map[string]any{"items": []string{"example/lib#8", "#15", "#15"}},
		}),
		ibTestCreateItem("unit", "Unit 42", map[string]any{
			"issue": 42, "introduced_by": map[string]any{"unknown": "日志不全"},
		}),
		ibTestCreateItem("unit", "Unit 43", map[string]any{"issue": 43}),
		ibTestCreateItem("task", "Task 44", map[string]any{"issue": 44}),
	))
	id41, id42, id43, id44 := out.Items[0].ID, out.Items[1].ID, out.Items[2].ID, out.Items[3].ID

	wantItems := []ItemID{unit15, unit8}
	sort.Slice(wantItems, func(i, j int) bool { return wantItems[i] < wantItems[j] })

	for _, tc := range []struct {
		item   ItemID
		want   *ibTestSnapshot
		origin DefectOrigin
	}{
		{
			item:   id41,
			want:   &ibTestSnapshot{Items: wantItems, Unknown: "", At: at, By: e.architect},
			origin: DefectOrigin{Items: wantItems, Unknown: "", At: at, By: e.architect},
		},
		{
			item:   id42,
			want:   &ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: at, By: e.architect},
			origin: DefectOrigin{Items: []ItemID{}, Unknown: "日志不全", At: at, By: e.architect},
		},
		{item: id43},
		{item: id44},
	} {
		change := ibTestCreatedChange(t, e, tc.item)
		var data map[string]json.RawMessage
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding change data %s: %v", change.Data, err)
		}
		if got, want := historyObjectKeys(t, change.Data), []string{"backfilled", "event", "item"}; !slices.Equal(got, want) {
			t.Errorf("event data keys = %v, want %v", got, want)
		}
		var itemRaw map[string]json.RawMessage
		if err := json.Unmarshal(data["item"], &itemRaw); err != nil {
			t.Fatalf("decoding item snapshot %s: %v", data["item"], err)
		}
		wantKeys := []string{"dependencies", "introduced_by", "issue", "kind", "owner", "parent", "title"}
		if got := historyObjectKeys(t, data["item"]); !slices.Equal(got, wantKeys) {
			t.Errorf("item %d snapshot keys = %v, want %v", tc.item, got, wantKeys)
		}
		rawIntro, ok := itemRaw["introduced_by"]
		if !ok {
			t.Errorf("item %d snapshot missing introduced_by", tc.item)
			continue
		}
		if tc.want == nil {
			ibTestRequireNull(t, "item "+strconv.Itoa(int(tc.item))+" introduced_by", rawIntro)
			continue
		}
		ibTestRequireSnapshot(t, "item "+strconv.Itoa(int(tc.item))+" introduced_by", rawIntro, *tc.want)
		ibTestRequireOrigin(t, e.f, tc.item, tc.origin)
	}

	created := ibTestCreatedChange(t, e, id41)
	var eventData struct {
		Item struct {
			IntroducedBy json.RawMessage `json:"introduced_by"`
		} `json:"item"`
	}
	if err := json.Unmarshal(created.Data, &eventData); err != nil {
		t.Fatalf("decoding created event data: %v", err)
	}
	ibTestRequireSnapshot(t, "created introduced_by", eventData.Item.IntroducedBy, ibTestSnapshot{
		Items: wantItems, Unknown: "", At: at, By: e.architect,
	})
}

// TestIntroducedByCreateKeepsDuplicateLookup checks introduced_by does not
// change duplicate detection, existing fields or created event count.
func TestIntroducedByCreateKeepsExistingBehavior(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	unit15 := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "Unit 15", Issue: createInt(15)})
	out, _ := e.ok("architect", ibTestCreateBody(
		ibTestCreateItem("task", "Task", map[string]any{"issue": 10}),
		ibTestCreateItem("unit", "Unit", map[string]any{
			"issue": 11, "parent": "#10", "introduced_by": map[string]any{"items": []string{strconv.Itoa(int(unit15))}},
		}),
	))
	if len(out.Items) != 2 {
		t.Fatalf("created %d items, want 2", len(out.Items))
	}
	if out.Items[0].Duplicate || out.Items[1].Duplicate {
		t.Errorf("initial items marked duplicate: %+v", out.Items)
	}
	events := createEventsOf(t, e.f, out.Items[1].ID)
	if len(events) != 1 || events[0].Event != EventCreated || events[0].Position != 1 {
		t.Errorf("created events = %+v, want one created event", events)
	}
	changes := e.changes()
	if len(changes) != 2 {
		t.Fatalf("changes = %d, want 2: %+v", len(changes), changes)
	}
	for _, change := range changes {
		if change.Kind != ChangeEvent || change.Ref == 0 {
			t.Errorf("change = %+v, want event change with event ID", change)
		}
	}
	var counts struct {
		Origins int64
		Units   int64
	}
	if err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := tx.Model(&defectOriginRow{}).Where("item_id = ?", out.Items[1].ID).Count(&counts.Origins).Error; err != nil {
			return err
		}
		return tx.Model(&defectOriginUnitRow{}).Where("item_id = ?", out.Items[1].ID).Count(&counts.Units).Error
	}); err != nil {
		t.Fatalf("counting origins: %v", err)
	}
	if counts.Origins != 1 || counts.Units != 1 {
		t.Errorf("origin row counts = {origins:%d units:%d}, want 1 and 1", counts.Origins, counts.Units)
	}
}
