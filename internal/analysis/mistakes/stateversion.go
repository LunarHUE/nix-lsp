package mistakes

import "strings"

const stateVersionHover = "Records the release this machine was first installed with. " +
	"Leave it unchanged when you upgrade: it does not choose which version you run.\n\n" +
	"Modules read it to keep old data working, so changing it can move data directories and switch services, " +
	"such as databases, to versions that cannot read the existing data."

const homeStateVersionHover = "Records the Home Manager release this configuration was first set up with. " +
	"Leave it unchanged when you upgrade: it does not choose which version you run.\n\n" +
	"Modules read it to keep old settings and data working, so changing it can move files and change program defaults."

// StateVersionHover returns Markdown that explains the option at path when that
// is system.stateVersion or home.stateVersion.
func StateVersionHover(path []string) (string, bool) {
	switch strings.Join(path, ".") {
	case "system.stateVersion":
		return stateVersionHover, true
	case "home.stateVersion":
		return homeStateVersionHover, true
	}
	return "", false
}
