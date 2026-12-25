package systemd

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestSections(t *testing.T) {
	if !strings.HasPrefix(tableText, "#") || !strings.Contains(strings.SplitN(tableText, "\n", 2)[0], "systemd") {
		t.Error("the table does not name its source")
	}
	for key, want := range map[string]string{
		"StartLimitIntervalSec": "Unit", "ConditionPathExists": "Unit", "Description": "Unit", "BusName": "Service",
		"WantedBy": "Install", "OnCalendar": "Timer", "ListenStream": "Socket", "PathExists": "Path",
		"MemoryLimit": "", "Unheard": "",
	} {
		if got := strings.Join(Sections(key), " "); got != want {
			t.Errorf("%s is in %q, want %q", key, got, want)
		}
	}
	for _, key := range []string{"ExecStart", "Restart", "User", "MemoryMax", "KillMode", "StartLimitBurst"} {
		if !slices.Contains(Sections(key), "Service") {
			t.Errorf("%s is not in Service: %v", key, Sections(key))
		}
	}
}

// TestData checks the size of the data and that every description has its parts.
func TestData(t *testing.T) {
	if n := len(tableText) + len(packed); n > 64<<10 {
		t.Errorf("the data is %d bytes", n)
	}
	if !strings.Contains(license(t), "GNU LESSER GENERAL PUBLIC LICENSE") {
		t.Error("the licence of systemd is missing")
	}
	total := 0
	for option, section := range options {
		all := Settings(section)
		if len(all) == 0 {
			t.Errorf("nothing for %s", option)
		}
		total += len(all)
		for _, s := range all {
			if len(s.Text) < 30 || len(s.Text) > 1200 || !strings.HasSuffix(s.Text, ".") && !strings.HasSuffix(s.Text, ")") {
				t.Errorf("%s: bad text %q", s.Name, s.Text)
			}
			if strings.Count(s.Text, "`")%2 != 0 || strings.ContainsAny(s.Text, "\x01\n") || strings.Contains(s.Text, "``") {
				t.Errorf("%s: broken Markdown in %q", s.Name, s.Text)
			}
			if !slices.Contains(Sections(s.Name), section) {
				t.Errorf("%s is described for %s, where systemd does not read it", s.Name, section)
			}
			if found, ok := Lookup(section, s.Name); !ok || found.Text != s.Text {
				t.Errorf("Lookup does not find %s in %s", s.Name, section)
			}
		}
	}
	if total < 900 {
		t.Errorf("only %d settings", total)
	}
}

func TestLookup(t *testing.T) {
	for _, c := range []struct{ section, name, page, values, text string }{
		{"Service", "ProtectSystem", "systemd.exec", "true false full strict", "Defaults to off."},
		{"Service", "ProtectSystem", "systemd.exec", "true false full strict", "If set to `strict` the entire file system hierarchy is mounted read-only"},
		{"Service", "ProtectKernelTunables", "systemd.exec", "true false", "Defaults to off."},
		{"Service", "Restart", "systemd.service", "no on-success on-failure on-abnormal on-watchdog on-abort always", "Defaults to `no`."},
		{"Service", "Type", "systemd.service", "simple exec forking oneshot dbus notify notify-reload idle", "start-up"},
		{"Mount", "Type", "systemd.mount", "", "file system type"},
		{"Service", "KillMode", "systemd.kill", "control-group mixed process none", "killed"},
		{"Service", "StandardOutput", "systemd.exec", "inherit null tty journal kmsg journal+console kmsg+console socket", "stdout"},
		{"Slice", "MemoryMax", "systemd.resource-control", "", "absolute limit"},
		{"Slice", "DevicePolicy", "systemd.resource-control", "auto closed strict", "device"},
		{"Timer", "Persistent", "systemd.timer", "true false", "Defaults to `false`."},
		{"Unit", "StartLimitAction", "systemd.unit", "none reboot reboot-force reboot-immediate poweroff poweroff-force poweroff-immediate exit exit-force soft-reboot soft-reboot-force kexec kexec-force halt halt-force halt-immediate", "rate limit"},
		// [Service] still accepts it, but only the page for [Unit] describes it.
		{"Service", "StartLimitBurst", "systemd.unit", "", "rate limit"},
		// It takes a list too, so these are not all values.
		{"Service", "Delegate", "systemd.resource-control", "", "Defaults to false."},
		{"Unit", "JobTimeoutRebootArgument", "systemd.unit", "", "reboot"},
	} {
		s, ok := Lookup(c.section, c.name)
		if !ok || s.Page != c.page || strings.Join(s.Values, " ") != c.values || !strings.Contains(s.Text, c.text) {
			t.Errorf("%s in %s: got %+v, %v", c.name, c.section, s, ok)
		}
	}
	if s, _ := Lookup("Service", "StandardOutput"); !s.More {
		t.Error("StandardOutput takes file:path too")
	}
	for _, c := range [][2]string{{"Service", "OnCalendar"}, {"Service", "Unheard"}, {"Unit", "ExecStart"}, {"", "ExecStart"}} {
		if s, ok := Lookup(c[0], c[1]); ok {
			t.Errorf("got %+v for %v", s, c)
		}
	}
}

func TestMarkdown(t *testing.T) {
	s, _ := Lookup("Service", "ProtectSystem")
	text := s.Markdown("Service")
	for _, want := range []string{
		"**ProtectSystem** in `[Service]`\n\n", "mounts the `/usr/`", "Values: `true`, `false`, `\"full\"`, `\"strict\"`",
		"[systemd.exec(5)](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#ProtectSystem=)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	s, _ = Lookup("Service", "MemoryLow")
	if text := s.Markdown("Service"); !strings.Contains(text, "html#MemoryMin=bytes,%20MemoryLow=bytes)") || strings.Contains(text, "Values") {
		t.Errorf("got\n%s", text)
	}
	s, _ = Lookup("Service", "StandardOutput")
	if text := s.Markdown("Service"); !strings.Contains(text, "`\"socket\"` and others") {
		t.Errorf("got\n%s", text)
	}
}

func TestMisspelled(t *testing.T) {
	for _, c := range []struct{ section, name, want string }{
		{"Service", "ProtectKernelTunable", "ProtectKernelTunables"},
		{"Service", "ExecStrat", "ExecStart"},
		{"Service", "Restrat", "Restart"},
		{"Timer", "OnCalender", "OnCalendar"},
		{"Unit", "ConditionPathExist", "ConditionPathExists"},
		// Real, once real, or real elsewhere.
		{"Service", "ProtectKernelTunables", ""},
		{"Service", "MemoryLimit", ""},
		{"Service", "CPUShares", ""},
		{"Service", "StartLimitInterval", ""},
		{"Service", "BlockIOWeight", ""},
		{"Service", "BlockIODeviceWeight", ""},
		{"Service", "PermissionsStartOnly", ""},
		{"Service", "ReadWriteDirectories", ""},
		{"Service", "CPUAccounting", ""},
		{"Unit", "BindTo", ""},
		{"Unit", "WantedBy", ""},
		{"Service", "OnCalendar", ""},
		// Close to nothing, to a key of another section, or to an old name.
		{"Service", "Unheard", ""},
		{"Service", "ProtectKernel", ""},
		{"Service", "OnCalender", ""},
		{"Service", "MemoryLimits", ""},
		{"Service", "X-ExecStart", ""},
		{"Unit", "ExecStrat", ""},
		{"", "ExecStrat", ""},
	} {
		if got := Misspelled(c.section, c.name); got != c.want {
			t.Errorf("%s in %s: got %q, want %q", c.name, c.section, got, c.want)
		}
	}
	// No name that systemd knows or knew is a misspelling, whatever the section.
	for name := range tables().known {
		for _, section := range options {
			if got := Misspelled(section, name); got != "" {
				t.Errorf("%s in %s: got %q", name, section, got)
			}
		}
	}
}

func license(t *testing.T) string {
	text, err := os.ReadFile("LICENSE.systemd")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
