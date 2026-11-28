package pg

import "slices"

// acceptedChecksums lists earlier checksums of migrations whose files were
// edited later without changing what they do (comment text only), so a
// database that applied the old bytes still migrates. Only ever add an entry
// for such an edit; a change to the statements needs a new migration.
var acceptedChecksums = map[string][]string{
	// 2026-11-28: example values in COMMENT texts made generic.
	"0003_issues":   {"0cbc275c8db2c959addde84be4a46f898e9044f0bfbda52b926bdf642477fa82"},
	"0006_ops":      {"8424f2187ef7fc5216c69198ec13fce1e1116180b756b6448a9778b850efb2db"},
	"0091_variants": {"07c493538994dd15abbc942a7f477afe5a602ec37463d2f058a0cc794f0adb77"},
	// 2026-11-28: references to internal notes dropped from comments.
	"0086_debug_files_blobs":        {"3d7b753dbdfc313a023c68d2cbbb5b4e50df13708987b07242cda3aed298faa7"},
	"0087_ingest_debugfile_ignored": {"61386ce4a6c06750ba110312af1fc5e051317d23f8e405c7afa52f5b8ccb214c"},
	"0090_web_analytics":            {"4f246fb899a931c54d3b36f57d928b67718e49d385c74c747bee71f2e105456a"},
	"0001_projects_auth":            {"f0c951a74dba6762b527a3f537c3a2ddd5845483b7c8e68e7a3b202562f0ecdf"},
	"0002_profiles":                 {"0cae486e7a7a0a1a3d4ff7aa739430911d1366ab46a411bb0e63a92e4c012b3a"},
	"0004_crash_events":             {"f70f0e4f4106e7755d54f9a1a925f811b0ca90d06ae6a3c486f75b8a50bf9bed"},
	"0020_people_pipeline":          {"d3812ec0419b5d774b4d7d0ce08ff549b62db0268447ca1cf9f78650b7fcf40e"},
	"0040_crash_pipeline":           {"c90059a612191d613b58d71f499eaba03e7249e3defd8793bed95fbaa8de0758"},
	"0081_ingest_accepted_counters": {"effc69a3697f1428e0680492172bf1ead4fc7f8b3686b384c033377366f39dab"},
}

// matches reports whether checksum, as recorded when the migration was
// applied, is this migration: the current file or an accepted earlier one.
func (m Migration) matches(checksum string) bool {
	return checksum == m.Checksum || slices.Contains(m.Accepted, checksum)
}
