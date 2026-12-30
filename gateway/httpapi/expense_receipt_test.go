package httpapi

import (
	"encoding/json"
	"github.com/zdypro888/nbco/store"
	"testing"
)

func TestPrivateReceiptIntake(t *testing.T) {
	db, _, user := openAdminAPIFixture(t)
	c := newTeamClient(t, db, user)
	upload := func(purpose string, status int) int64 {
		return c.uploadFor("小票.txt", "打印纸 15 元", "receipt-intake", purpose, status)
	}
	id := upload("receipt", 200)
	if upload("receipt", 200) != id {
		t.Fatal("receipt replay changed file ID")
	}
	upload("", 409)
	f, err := db.ExpenseReceipt(t.Context(), user.ID, id)
	if err != nil || f.Source != store.FileSourceReceipt {
		t.Fatalf("file: %v %v", f, err)
	}
	var listing struct {
		Files     []fileJSON
		Materials []json.RawMessage
	}
	if err := json.Unmarshal([]byte(c.request("GET", "/api/files", "", "", 200)), &listing); err != nil || len(listing.Materials) != 0 || len(listing.Files) != 1 || listing.Files[0].Purpose != "receipt" {
		t.Fatalf("file listing %+v, %v", listing, err)
	}
	jobs, err := db.ClaimFilesForContentIndex(t.Context(), 10, "test")
	if err != nil || len(jobs) > 0 {
		t.Fatalf("receipt leaked into index: %v %v", jobs, err)
	}
	stats, err := db.FileContentIndexStats(t.Context())
	if err != nil || stats.Pending != 0 {
		t.Fatalf("receipt counted as stuck: %v %v", stats, err)
	}
}
