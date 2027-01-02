package migrations

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestEmbeddedMigrationsAreOrderedAndPaired(t *testing.T) {
	ups, err := listUpMigrations(files)
	if err != nil {
		t.Fatalf("listUpMigrations() error = %v", err)
	}
	if len(ups) == 0 {
		t.Fatal("expected at least one embedded up migration")
	}
	for _, up := range ups {
		down, err := downMigrationName(up)
		if err != nil {
			t.Fatalf("downMigrationName(%q) error = %v", up, err)
		}
		body, err := fs.ReadFile(files, down)
		if err != nil {
			t.Fatalf("missing matching down migration %q for %q: %v", down, up, err)
		}
		if strings.TrimSpace(string(body)) == "" {
			t.Fatalf("down migration %q is empty", down)
		}
	}
}

func TestListUpMigrationsSorting(t *testing.T) {
	fsys := fstest.MapFS{
		"0002_second.up.sql":   {Data: []byte("SELECT 1;")},
		"0001_first.up.sql":    {Data: []byte("SELECT 1;")},
		"0001_first.down.sql":  {Data: []byte("SELECT 1;")},
		"0002_second.down.sql": {Data: []byte("SELECT 1;")},
	}
	got, err := listUpMigrations(fsys)
	if err != nil {
		t.Fatalf("listUpMigrations() error = %v", err)
	}
	if len(got) != 2 || got[0] != "0001_first.up.sql" || got[1] != "0002_second.up.sql" {
		t.Fatalf("listUpMigrations() = %v, want [0001_first.up.sql 0002_second.up.sql]", got)
	}
}

func TestDownMigrationName(t *testing.T) {
	got, err := downMigrationName("0001_platform_metadata.up.sql")
	if err != nil {
		t.Fatalf("downMigrationName() error = %v", err)
	}
	if got != "0001_platform_metadata.down.sql" {
		t.Fatalf("downMigrationName() = %q, want 0001_platform_metadata.down.sql", got)
	}
	if _, err := downMigrationName("0001_platform_metadata.sql"); err == nil {
		t.Fatal("downMigrationName() error = nil for invalid suffix, want error")
	}
}

func TestChecksumBytesNormalizesLineEndings(t *testing.T) {
	lf := []byte("CREATE TABLE example (\n    id integer PRIMARY KEY\n);\n")
	crlf := []byte("CREATE TABLE example (\r\n    id integer PRIMARY KEY\r\n);\r\n")
	cr := []byte("CREATE TABLE example (\r    id integer PRIMARY KEY\r);\r")

	sumLF := checksumBytes(lf)
	if len(sumLF) != 64 {
		t.Fatalf("checksum length = %d, want 64", len(sumLF))
	}
	if got := checksumBytes(crlf); got != sumLF {
		t.Fatalf("CRLF checksum = %q, want LF checksum %q", got, sumLF)
	}
	if got := checksumBytes(cr); got != sumLF {
		t.Fatalf("CR checksum = %q, want LF checksum %q", got, sumLF)
	}
	if got := checksumBytes([]byte("CREATE TABLE other (id integer);")); got == sumLF {
		t.Fatal("expected different SQL content to produce a different checksum")
	}
}

func TestComputeStatusClassifiesAndSortsDeterministically(t *testing.T) {
	fsys := fstest.MapFS{
		"0004_pending.up.sql":    {Data: []byte("SELECT 4;")},
		"0002_drifted.up.sql":    {Data: []byte("SELECT 20;")},
		"0001_applied.up.sql":    {Data: []byte("SELECT 1;")},
		"0003_unrecorded.up.sql": {Data: []byte("SELECT 3;")},
	}
	embedded, err := loadUpMigrations(fsys)
	if err != nil {
		t.Fatalf("loadUpMigrations() error = %v", err)
	}

	sum1 := checksumBytes([]byte("SELECT 1;"))
	wrongSum2 := checksumBytes([]byte("SELECT 2;"))
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

	applied := []appliedMigration{
		{version: "0005_missing.up.sql", appliedAt: now, checksum: &sum1},
		{version: "0003_unrecorded.up.sql", appliedAt: now, checksum: nil},
		{version: "0002_drifted.up.sql", appliedAt: now, checksum: &wrongSum2},
		{version: "0001_applied.up.sql", appliedAt: now, checksum: &sum1},
	}

	records := computeStatus(embedded, applied)
	if len(records) != 5 {
		t.Fatalf("len(records) = %d, want 5", len(records))
	}

	want := []struct {
		version string
		state   State
	}{
		{"0001_applied.up.sql", StateApplied},
		{"0002_drifted.up.sql", StateDrifted},
		{"0003_unrecorded.up.sql", StateUnrecordedChecksum},
		{"0004_pending.up.sql", StatePending},
		{"0005_missing.up.sql", StateMissingEmbedded},
	}
	for i, w := range want {
		if records[i].Version != w.version || records[i].State != w.state {
			t.Fatalf("records[%d] = (%s, %s), want (%s, %s)", i, records[i].Version, records[i].State, w.version, w.state)
		}
	}

	if err := validateRecords(records, false); err == nil {
		t.Fatal("validateRecords(..., false) error = nil, want error for drifted and missing migrations")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "0002_drifted.up.sql") || !strings.Contains(msg, "0005_missing.up.sql") {
			t.Fatalf("validateRecords error = %q, want both drifted and missing versions listed", msg)
		}
	}
}

func TestValidateRecordsRequireLatest(t *testing.T) {
	now := time.Now().UTC()
	sum := checksumBytes([]byte("SELECT 1;"))
	records := []MigrationRecord{
		{Version: "0001_applied.up.sql", State: StateApplied, AppliedAt: &now, ExpectedChecksum: sum, RecordedChecksum: sum},
		{Version: "0002_pending.up.sql", State: StatePending, ExpectedChecksum: sum},
		{Version: "0003_unrecorded.up.sql", State: StateUnrecordedChecksum, AppliedAt: &now, ExpectedChecksum: sum},
	}
	if err := validateRecords(records, false); err != nil {
		t.Fatalf("validateRecords(false) unexpected error = %v", err)
	}
	err := validateRecords(records, true)
	if err == nil {
		t.Fatal("validateRecords(true) error = nil, want error for pending migration")
	}
	if !strings.Contains(err.Error(), "0002_pending.up.sql") {
		t.Fatalf("validateRecords(true) error = %q, want pending version listed", err.Error())
	}
}
