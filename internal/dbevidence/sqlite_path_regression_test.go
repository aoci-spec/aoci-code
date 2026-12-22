package dbevidence

import "testing"

func TestIsUnsafeSQLitePathRejectsMixedSlashUNCAndRootDevice(t *testing.T) {
	unsafe := []string{
		`\\server\share\app.db`,
		`//server/share/app.db`,
		`\/server/share/app.db`,
		`/\server/share/app.db`,
		`\??\UNC\server\share\app.db`,
		`/??/UNC/server/share/app.db`,
		`\\?\C:\data\app.db`,
	}
	for _, p := range unsafe {
		if !IsUnsafeSQLitePath(p) {
			t.Fatalf("IsUnsafeSQLitePath(%q) = false, want true", p)
		}
	}
	safe := []string{
		`data/app.db`,
		`/var/lib/app/app.db`,
		`C:\data\app.db`,
	}
	for _, p := range safe {
		if IsUnsafeSQLitePath(p) {
			t.Fatalf("IsUnsafeSQLitePath(%q) = true, want false", p)
		}
	}
}
