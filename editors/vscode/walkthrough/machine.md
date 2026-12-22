# One configuration at a time

nixls lists what it finds in `nixosConfigurations`, `darwinConfigurations` and
`homeConfigurations`, and picks one. Values and errors come from that one.

The `{}` button in the status bar shows which one it is, with a link to change it. If
the evaluation failed, it has a link to the error.
