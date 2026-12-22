# Evaluation runs code

nixls runs `nix` on the flake you have open, now and after each save. **That runs
the Nix code of the repository.** Turn it on only for code you trust.

You then get:

- the value of an option on hover, and the places that set it
- evaluation errors on the line that caused them
- a preview of the packages that a rebuild would change

It does not build your system. nixls stops an evaluation that takes more than 4096 MB
of memory or 180 seconds. You can change both in the settings.

To turn it off again, set `nixls.eval.enable` to `false`.
