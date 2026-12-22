package datadiag

import "testing"

// TestLeadingCommentKeepsModule wraps one module in everything that leaves its
// value alone. The option check has to see the same typo each time.
func TestLeadingCommentKeepsModule(t *testing.T) {
	const body = "{ networking.firewall.enabel = true; }"
	for _, src := range []string{
		"{ config, ... }: " + body,
		"# a module\n{ config, ... }: " + body,
		"/* a */ # b\n{ config, ... }: " + body,
		"({ config, ... }: (" + body + "))",
		"{ config, ... }: let x = 1; in " + body,
		"{ config, ... }: with config; " + body,
		"{ config, ... }: assert true; " + body,
		"{ config, ... }: { networking = with config; { firewall.enabel = true; }; }",
	} {
		diags := optionDiags(t, src)
		if len(diags) != 1 || diags[0].Code != CodeUnknownOption {
			t.Errorf("%s\n got %+v, want one unknown option", src, diags)
		}
	}
}
