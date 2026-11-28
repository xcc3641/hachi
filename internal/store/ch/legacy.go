package ch

import "slices"

// acceptedChecksums lists earlier checksums of migrations whose files were
// edited later without changing what they do (comment text only), so a
// database that applied the old bytes still migrates. Only ever add an entry
// for such an edit; a change to the statements needs a new migration.
var acceptedChecksums = map[string][]string{
	// 2026-11-28: example values in comments made generic.
	"0007_variant": {"98f005ce6aa1d5cfc15cbbcec8e82dcb9fa9394f5730d2ac8a025b635bccdeb6"},
	// 2026-11-28: references to internal notes dropped from comments.
	"0001_events":      {"460de2103aee26636f0c5698178b95cbb787d4783e35dd1ce1dfe8d271a81fd8"},
	"0006_daily_users": {"b71b51dfa634d799b8cedca6abfa0391edca86c54e92b7e8b11065b102cdd680"},
}

// matches reports whether checksum, as recorded when the migration was
// applied, is this migration: the current file or an accepted earlier one.
func (m Migration) matches(checksum string) bool {
	return checksum == m.Checksum || slices.Contains(m.Accepted, checksum)
}
