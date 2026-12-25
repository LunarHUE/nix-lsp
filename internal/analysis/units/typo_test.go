package units

import (
	"fmt"
	"strings"
	"testing"
)

func TestTypos(t *testing.T) {
	const right = "{ systemd.services.nas-storage = { }; systemd.timers.nas-storage = { }; }"
	unit := func(body string) string { return "{ systemd.services.other-one = { " + body + " }; }" }
	for _, tc := range []struct{ name, source, other, want string }{
		{"swapped letters", unit(`after = [ "nas-sotrage.service" ];`), right, "nas-sotrage.service nas-storage.service"},
		{"dropped letter", unit(`after = [ "nas-storge.service" ];`), right, "nas-storge.service nas-storage.service"},
		{"added letter", unit(`after = [ "nas-stoorage.service" ];`), right, "nas-stoorage.service nas-storage.service"},
		{"another letter", unit(`after = [ "nas-stprage.service" ];`), right, "nas-stprage.service nas-storage.service"},
		{"in the same file", `{ systemd.services = { nas-storage = { }; other-one.after = [ "nas-storge.service" ]; }; }`, "{ }", "nas-storge.service nas-storage.service"},
		{"twice in one unit", unit(`after = [ "nas-storge.service" ]; wants = [ "nas-storge.service" ];`), right, "nas-storge.service nas-storage.service, nas-storge.service nas-storage.service"},
		{"a section", unit(`unitConfig.After = "nas-storge.service";`), right, "nas-storge.service nas-storage.service"},

		{"right", unit(`after = [ "nas-storage.service" ];`), right, ""},
		{"far", unit(`after = [ "nas-strge.service" ];`), right, ""},
		{"another kind", unit(`after = [ "nas-storge.socket" ];`), right, ""},
		{"two near ones", unit(`after = [ "nas-storge.service" ];`), "{ systemd.services = { nas-storage = { }; nas-storxge = { }; }; }", ""},
		{"used by another unit", `{ systemd.services = { a.after = [ "nas-storge.service" ]; b.after = [ "nas-storge.service" ]; }; }`, right, ""},
		{"used in another file", unit(`after = [ "nas-storge.service" ];`), `{ systemd.services = { nas-storage = { }; }; x = "nas-storge.service"; }`, ""},
		{"in a script", unit(`after = [ "nas-storge.service" ]; script = "systemctl start nas-storge";`), right, ""},
		{"user unit", `{ systemd.user.services.a.after = [ "nas-storge.service" ]; }`, right, ""},
		{"computed name", unit(`after = [ "nas-storge.service" ];`), "{ systemd.services = { nas-storage = { }; \"nas-${x}\" = { }; }; }", ""},
		{"unknown names", unit(`after = [ "nas-storge.service" ];`), "{ systemd = { services.nas-storage = { }; services = f x; }; }", ""},
		{"another computed name", unit(`after = [ "nas-storge.service" ];`), "{ systemd.services = { nas-storage = { }; \"web-${x}\" = { }; }; }", "nas-storge.service nas-storage.service"},
		{"known", `{ systemd.services.a.after = [ "sshd-keygen.service" ]; systemd.services.sshd-keygens = { }; }`, "{ }", ""},
		{"numbers", unit(`after = [ "nas-storage1.service" ];`), "{ systemd.services.nas-storage2 = { }; }", ""},
		{"short", unit(`after = [ "nasx.service" ];`), "{ systemd.services.nasy = { }; }", ""},
		{"short word", unit(`after = [ "edge-text.service" ];`), "{ systemd.services.edge-test = { }; }", ""},
		{"letter at the end", unit(`after = [ "nas-storages.service" ];`), right, ""},
		{"letter at the start", unit(`after = [ "nas-umount.service" ];`), "{ systemd.services.nas-mount = { }; }", ""},
		{"dash", unit(`after = [ "nasstorage.service" ];`), right, ""},
		{"instance", unit(`after = [ "nas-storge@a.service" ];`), "{ systemd.services.\"nas-storage@\" = { }; }", ""},
		{"specifier", unit(`after = [ "nas-storge%i.service" ];`), right, ""},
		{"mount", unit(`after = [ "nas-storge.mount" ];`), `{ systemd.mounts = [ { where = "/nas/storage"; } ]; }`, ""},
		{"elsewhere", `{ x = "nas-storge.service"; }`, right, ""},
		{"not NixOS", `{ my.systemd.services.a.after = [ "nas-storge.service" ]; }`, right, ""},
		{"another machine", unit(`after = [ "nas-storge.service" ];`), `{ containers.a.config.systemd.services.nas-storage = { }; }`, ""},
		{"another flake", unit(`after = [ "nas-storge.service" ];`), "# far\n" + right, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, other := extract(t, tc.source), extract(t, tc.other)
			index := NewIndex(map[string]*File{"a.nix": f, "b.nix": other})
			typos, _ := f.Typos("a.nix", []byte(tc.source), index, func(string) bool { return !strings.HasPrefix(tc.other, "# far") })
			var got []string
			for _, typo := range typos {
				got = append(got, fmt.Sprint(typo.Ref.Text, " ", typo.Right))
			}
			if got := strings.Join(got, ", "); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A file asks for the other files only if they can matter.
func TestTyposAsk(t *testing.T) {
	for source, want := range map[string]bool{
		`{ systemd.services.a.after = [ "nas-storge.service" ]; }`:                                      true,
		`{ systemd.services.a.after = [ "network.target" "sshd.service" ]; x = "nas-storge.service"; }`: false,
		`{ systemd.services = { nas-storage = { }; a.after = [ "nas-storage.service" ]; }; }`:           false,
	} {
		if _, ask := extract(t, source).Typos("a.nix", []byte(source), nil, nil); ask != want {
			t.Errorf("%s: got %t", source, ask)
		}
	}
}

func TestIndex(t *testing.T) {
	x := NewIndex(map[string]*File{
		"a.nix": extract(t, `{ systemd.services."a@" = { }; systemd.services."a@b" = { }; }`),
		"b.nix": extract(t, `{ systemd.services."a@" = { }; systemd.services.c.after = [ "a@b.service" "a@.service" "c.service" ]; }`),
	})
	for name, got := range map[string][]string{
		"a.nix b.nix": x.Defining("a@b.service"), "b.nix": x.Naming("a@.service"), "": x.Defining("d.service"), "b.nix ": x.Naming("c.service"),
	} {
		if strings.Join(got, " ") != strings.TrimSpace(name) {
			t.Errorf("got %q, want %q", got, name)
		}
	}
}
