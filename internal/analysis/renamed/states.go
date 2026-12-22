package renamed

//go:generate go run ./gen

// A State is one state of the modules that the table was read from.
type State struct {
	Release string // the release this became, or "" for the development branch
	Date    string // when Rev was committed, as YYYY-MM-DD
	Rev     string
}

// NixOSStates and HomeManagerStates list the states read, oldest first. Every release is
// read at its first commit, so what it lists holds for the whole release.
var (
	NixOSStates = []State{
		{"24.11", "2024-11-14", "8b27c1239e5c421a2bbc2c65d52e4a6fbf2ff296"},
		{"25.05", "2025-05-23", "11cb3517b3af6af300dd6c055aeda73c9bf52c48"},
		{"25.11", "2025-11-30", "871b9fd269ff6246794583ce4ee1031e1da71895"},
		{"26.05", "2026-05-30", "8c50a710ddca43d7a530fb805ad55bde8d0141c5"},
		{"26.11", "2026-12-03", "dd3cfcafd3168dacca0c76edcb40f60247041ade"},
		{"", "2026-12-22", "b28f29fe34b1e08ca41870798ecc432a0c1d1397"},
	}
	HomeManagerStates = []State{
		{"24.11", "2024-11-24", "f3111f62a23451114433888902a55cf0692b408d"},
		{"25.05", "2025-05-31", "282e1e029cb6ab4811114fc85110613d72771dea"},
		{"25.11", "2025-11-30", "3fdd076e08049a9c7a83149b270440d9787d2df5"},
		{"26.05", "2026-05-25", "b179bde238977f7d4454fc770b1a727eaf55111c"},
		{"26.11", "2026-12-05", "945015d13ccc171a2d58cc5dff9c0ed4331549e1"},
		{"", "2026-12-22", "69436795f4d77a0db0af50be012a19f746a44517"},
	}
)
