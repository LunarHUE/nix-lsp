lib: self: super:
with self;
let
  mapAliases = aliases: aliases;
in
mapAliases {
  oldTool = tool; # Added 2020-01-01
  olderTool = throw "'olderTool' has been removed";
}
// { }
