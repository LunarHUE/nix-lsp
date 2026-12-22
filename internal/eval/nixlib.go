package eval

import "strings"

// library is the Nix side of the package. The repl reads one line at a time, so
// it has no comments of its own and its lines are joined.
//
//	find     follows a path through the option tree. Below a submodule it uses the
//	         option's valueMeta, which newer module systems have. Where the options
//	         end it returns the last one and the rest of the path.
//	dig      takes the rest of a path out of one definition, through mkIf, mkMerge
//	         and mkForce.
//	show     describes a value as JSON without copying a path to the store,
//	         reading a file or going deep.
//	option   answers a question about one option.
//	walk     lists the options for the options index, in the format of
//	         options.json.
//	installed is what ends up on the PATH, and packages lists its names.
var library = strings.Join(strings.Fields(`
let
  b = builtins;
  kind = v: if b.isAttrs v then v._type or null else null;
  isOpt = o: kind o == "option";
  try = v: b.tryEval (b.deepSeq v v);
  safe = f: v: let r = try (f v); in if r.success then r.value else { _ = "error"; };
  plain = s: b.unsafeDiscardStringContext s;
  take = n: l: b.genList (b.elemAt l) (if b.length l < n then b.length l else n);
  over = n: l: if b.length l > n then b.length l - n else 0;

  find = meta: o: p:
    if isOpt o then
      if p == [ ] then { opt = o; rest = [ ]; }
      else let s = if meta && o ? valueMeta then below meta o.valueMeta p else null;
        in if s == null then { opt = o; rest = p; } else s
    else if p == [ ] || !(b.isAttrs o) || !(b.hasAttr (b.head p) o) then null
    else find meta (b.getAttr (b.head p) o) (b.tail p);
  below = meta: m: p:
    let a = m.attrs or { }; h = b.head p; in
    if m ? configuration then find meta m.configuration.options p
    else if b.isAttrs a && b.hasAttr h a && b.length p > 1 && (b.getAttr h a) ? configuration
      then find meta (b.getAttr h a).configuration.options (b.tail p)
    else null;

  unwrap = prio: v:
    if kind v == "override" then unwrap v.priority v.content
    else if kind v == "if" then (if v.condition then unwrap prio v.content else [ ])
    else if kind v == "merge" then b.concatMap (unwrap prio) v.contents
    else if kind v == "order" then unwrap prio v.content
    else if kind v == "definition" then unwrap prio v.value
    else [ { inherit prio; value = v; } ];
  dig = p: prio: v:
    if p == [ ] then unwrap prio v
    else b.concatMap
      (x: if b.isAttrs x.value && b.hasAttr (b.head p) x.value
        then dig (b.tail p) x.prio (b.getAttr (b.head p) x.value) else [ ])
      (unwrap prio v);
  pick = p: v:
    if p == [ ] then { found = true; value = v; }
    else if b.isAttrs v && b.hasAttr (b.head p) v then pick (b.tail p) (b.getAttr (b.head p) v)
    else { found = false; };

  show = n: v:
    if v == null || b.isBool v || b.isInt v || b.isFloat v then v
    else if b.isString v then
      (if b.stringLength v > 2000 then { _ = "long"; n = b.stringLength v; } else plain v)
    else if b.isPath v then { _ = "path"; p = toString v; }
    else if b.isFunction v then { _ = "function"; }
    else if b.isList v then
      if n > 4 then { _ = "cut"; }
      else { _ = "list"; v = map (safe (show (n + 1))) (take 30 v); more = over 30 v; }
    else if !(b.isAttrs v) then { _ = b.typeOf v; }
    else if (v.type or null) == "derivation" then { _ = "drv"; p = plain (v.name or "without a name"); }
    else if kind v == "override" then { _ = "prio"; prio = v.priority; v = show n v.content; }
    else if kind v == "if" then (if v.condition then show n v.content else { _ = "off"; })
    else if kind v == "merge" then
      { _ = "merge"; v = map (safe (show n)) (take 30 v.contents); more = over 30 v.contents; }
    else if kind v == "order" then show n v.content
    else if v ? _type && v ? text then { _ = "code"; p = plain v.text; }
    else if v ? _type then { _ = plain v._type; }
    else if v ? outPath then { _ = "path"; p = plain (toString v.outPath); }
    else if n > 4 then { _ = "cut"; }
    else let names = b.attrNames v; in {
      _ = "attrs"; more = over 30 names;
      v = map (k: [ k (safe (show (n + 1)) (b.getAttr k v)) ]) (take 30 names);
    };

  text = d: if b.isString d then plain d else if b.isAttrs d && d ? text then plain d.text else "";
  default = o:
    if o ? defaultText then
      (if b.isString o.defaultText then { _ = "code"; p = plain o.defaultText; } else show 0 o.defaultText)
    else if o ? default then show 0 o.default
    else null;

  option = c: a:
    let
      f = find a.meta c.options a.path;
      o = f.opt;
      prio = if o ? highestPrio then o.highestPrio else null;
      defined = o.isDefined or false;
      v = if defined then pick f.rest o.value else { found = false; };
      defs = b.concatMap
        (d: map (x: { file = toString d.file; prio = x.prio; value = if a.values then safe (show 0) x.value else null; })
          (if a.values || f.rest != [ ] then dig f.rest prio d.value else [ { inherit prio; value = null; } ]))
        (o.definitionsWithLocations or [ ]);
    in
    if f == null then { found = false; }
    else {
      found = true;
      loc = map toString o.loc;
      rest = f.rest;
      type = if f.rest == [ ] then plain (o.type.description or "") else "";
      description = if f.rest == [ ] then text (o.description or "") else "";
      hasDefault = o ? default || o ? defaultText;
      default = if a.values && f.rest == [ ] then safe (x: x) (default o) else null;
      inherit prio;
      set = if f.rest == [ ] then defined && (prio == null || prio < 1500) else defs != [ ];
      hasValue = v.found;
      value = if v.found && a.values then safe (show 0) v.value else null;
      definitions = defs;
      declarations = map declared (o.declarations or [ ]);
    };
  declared = d: if b.isAttrs d then plain (d.name or "") else plain (toString d);
  users = c: b.attrNames (c.config.home-manager.users or { });

  simple = v: v == null || b.isBool v || b.isInt v || b.isFloat v || (b.isString v && b.stringLength v < 200);
  entry = o: {
    loc = map toString o.loc;
    type = plain (o.type.description or "");
    description = text (o.description or "");
    readOnly = o.readOnly or false;
    declarations = map declared (o.declarations or [ ]);
  } // (
    if o ? defaultText then { default = { _type = "literalExpression"; text = text o.defaultText; }; }
    else if o ? default && simple o.default then { default = if b.isString o.default then plain o.default else o.default; }
    else { }
  );
  walk = n: deep: o:
    if isOpt o then
      let
        seen = if o.internal or false then false else o.visible or true;
        subs = o.type.getSubOptions o.loc;
      in
      if seen == false then [ ]
      else (if seen == "transparent" then [ ] else [ (entry o) ])
        ++ (if seen == "shallow" || deep > 8 || !(o ? type) || !(o.type ? getSubOptions) then [ ]
          else walk 0 (deep + 1) (b.removeAttrs subs [ "_module" "_freeformOptions" ]))
    else if b.isAttrs o && n < 40 then
      b.concatMap (k: if k == "_module" then [ ] else walk (n + 1) deep (b.getAttr k o)) (b.attrNames o)
    else [ ];
  at = o: p: if p == [ ] then o else at (b.getAttr (b.head p) o) (b.tail p);
  children = c: p: let o = at c.options p; in if isOpt o || !(b.isAttrs o) then [ ] else b.attrNames o;
  list = c: a: b.concatMap (k: walk 0 0 (b.getAttr k (at c.options a.path))) a.names;

  package = p:
    let d = b.parseDrvName (p.name or "without a name"); in
    if !(b.isAttrs p) then [ ]
    else [ [ (plain (p.pname or d.name)) (plain (toString (p.version or d.version))) ] ];
  installed = c:
    let
      cfg = c.config;
      home = u: u.home.packages or [ ];
    in
    (cfg.environment.systemPackages or [ ])
      ++ home cfg
      ++ b.concatMap (u: u.packages or [ ]) (b.attrValues (cfg.users.users or { }))
      ++ b.concatMap home (b.attrValues (cfg.home-manager.users or { }));
  packages = c:
    b.concatMap (p: let r = try (package p); in if r.success then r.value else [ ]) (installed c);
  check = c:
    if c ? activationPackage then plain c.activationPackage.drvPath
    else if c.config ? system.build.toplevel then plain c.config.system.build.toplevel.drvPath
    else b.seq (b.attrNames c.config) "";
in
{ inherit option users children list installed packages check; }
`), " ")

// The names below live in the repl. They are defined after the flake's outputs
// have been, so an output with the same name does not replace them.
const (
	libName   = "nixls__lib"
	hostsName = "nixls__hosts_"
)

// Host names one configuration of the flake.
type Host struct {
	// Kind is the flake output it is under, such as "nixosConfigurations".
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// hostKinds are the flake outputs that hold configurations.
var hostKinds = []string{"nixosConfigurations", "darwinConfigurations", "homeConfigurations"}

// valid reports whether h can be looked up. Its name is always passed as data.
func (h Host) valid() bool {
	for _, kind := range hostKinds {
		if h.Kind == kind {
			return h.Name != ""
		}
	}
	return false
}

// expr is the configuration itself.
func (h Host) expr() string {
	return "(builtins.getAttr " + nixArgument(h.Name) + " " + hostsName + h.Kind + ")"
}

// prepare gives a new session the library and the configurations.
func prepare(s *session) {
	s.define(libName, library)
	for _, kind := range hostKinds {
		// The second line fails when the flake has no such output.
		s.define(hostsName+kind, "{ }")
		s.define(hostsName+kind, kind)
	}
}

// hostsExpr lists the names of all configurations.
func hostsExpr() string {
	parts := make([]string, len(hostKinds))
	for i, kind := range hostKinds {
		parts[i] = kind + " = builtins.attrNames " + hostsName + kind + ";"
	}
	return "{ " + strings.Join(parts, " ") + " }"
}
