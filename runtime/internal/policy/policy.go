package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/config"
)

const maxSymlinkHops = 40

// Config configures the fail-closed ACP permission evaluator.
type Config struct {
	Mode      string // "draft" | "ask"
	DraftDir  string
	FlakePath string
	ShellDir  string
}

// Decision is the result of evaluating an ACP permission request.
type Decision struct {
	Allow    bool
	OptionID string
	Reason   string
}

// Evaluator decides whether an ACP permission request may be auto-approved.
type Evaluator struct {
	cfg Config
}

// NewEvaluator constructs an Evaluator with normalized configuration.
func NewEvaluator(cfg Config) *Evaluator {
	return &Evaluator{cfg: cfg}
}

// Evaluate checks whether req can be auto-approved using an allow_once option.
// Any unknown, ambiguous, or out-of-scope request fails closed (Allow: false).
func (e *Evaluator) Evaluate(req acp.PermissionRequest) Decision {
	if e == nil || strings.ToLower(strings.TrimSpace(e.cfg.Mode)) != config.PolicyDraft {
		return Decision{Reason: "policy mode requires interactive approval"}
	}

	optID := findAllowOnceOption(req.Options)
	if optID == "" {
		return Decision{Reason: "no allow_once option offered"}
	}

	draftRoot, draftErr := resolvePath(e.cfg.DraftDir, "")
	if e.cfg.DraftDir == "" || draftErr != nil {
		return Decision{Reason: "draft directory unavailable"}
	}
	shellRoot, _ := resolvePath(e.cfg.ShellDir, "")
	flakeRoot, _ := resolvePath(e.cfg.FlakePath, "")

	kind := strings.ToLower(strings.TrimSpace(req.ToolCall.Kind))
	switch kind {
	case "read":
		ep, ok := extractTargetPaths(req.ToolCall, draftRoot)
		if !ok || len(ep.all) == 0 {
			return Decision{Reason: "missing or unresolvable target path"}
		}
		for _, p := range ep.all {
			if isWithin(p, draftRoot) {
				if isDraftVCS(p, draftRoot) {
					return Decision{Reason: "VCS metadata requires approval"}
				}
				continue
			}
			if shellRoot != "" && isWithin(p, shellRoot) {
				continue
			}
			if flakeRoot != "" && isWithin(p, flakeRoot) {
				rel, err := filepath.Rel(flakeRoot, p)
				if err != nil || isSecretRelPath(rel) {
					return Decision{Reason: "secret-like path requires approval"}
				}
				continue
			}
			return Decision{Reason: "read path outside allowed roots"}
		}
		return Decision{Allow: true, OptionID: optID, Reason: "read-only within allowed roots"}

	case "search":
		ep, ok := extractTargetPaths(req.ToolCall, draftRoot)
		if !ok || len(ep.all) == 0 {
			return Decision{Reason: "missing or unresolvable target path"}
		}
		for _, p := range ep.all {
			if isWithin(p, draftRoot) {
				if p == draftRoot || isDraftVCS(p, draftRoot) {
					return Decision{Reason: "search on draft root or VCS metadata requires approval"}
				}
				continue
			}
			if shellRoot != "" && isWithin(p, shellRoot) {
				continue
			}
			return Decision{Reason: "search path outside allowed roots"}
		}
		return Decision{Allow: true, OptionID: optID, Reason: "search within allowed roots"}

	case "edit", "delete", "move":
		ep, ok := extractTargetPaths(req.ToolCall, draftRoot)
		if !ok || len(ep.all) == 0 {
			return Decision{Reason: "missing or unresolvable target path"}
		}
		if kind == "move" && (ep.rawCount < 2 || distinctCount(ep.posix) < 2 || distinctCount(ep.lex) < 2) {
			return Decision{Reason: "move requires both source and destination paths"}
		}
		for _, p := range ep.all {
			if !isWithin(p, draftRoot) {
				return Decision{Reason: "write target outside draft directory"}
			}
			if p == draftRoot {
				return Decision{Reason: "refusing mutation of draft root"}
			}
			if isDraftProtectedForWrite(p, draftRoot) {
				return Decision{Reason: "protected draft path requires approval"}
			}
		}
		return Decision{Allow: true, OptionID: optID, Reason: "mutation within draft directory"}

	case "execute":
		argv, ok := extractCommandArgv(req.ToolCall.RawInput, draftRoot)
		if !ok {
			return Decision{Reason: "command rejected or unparseable"}
		}
		if !isSafeKnitCommand(argv, draftRoot) {
			return Decision{Reason: "command not in safe knit allowlist"}
		}
		return Decision{Allow: true, OptionID: optID, Reason: "safe knit CLI command"}

	default:
		return Decision{Reason: "tool kind requires interactive approval"}
	}
}

func distinctCount(paths []string) int {
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		seen[p] = struct{}{}
	}
	return len(seen)
}

func findAllowOnceOption(options []acp.PermissionOption) string {
	for _, opt := range options {
		if strings.EqualFold(strings.TrimSpace(opt.Kind), "allow_once") && opt.OptionID != "" {
			return opt.OptionID
		}
	}
	return ""
}

func normalizeKey(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	k = strings.ReplaceAll(k, "_", "")
	k = strings.ReplaceAll(k, "-", "")
	return k
}

var (
	singlePathKeySet = map[string]struct{}{
		"path": {}, "filepath": {}, "targetfile": {}, "file": {},
		"directory": {}, "dir": {}, "dirpath": {}, "directorypath": {}, "searchpath": {},
		"source": {}, "destination": {}, "from": {}, "to": {}, "src": {}, "dst": {},
		"sourcepath": {}, "targetpath": {}, "frompath": {}, "topath": {}, "srcpath": {}, "dstpath": {},
		"oldpath": {}, "newpath": {}, "destpath": {}, "destinationpath": {},
		"absolutepath": {}, "target": {},
	}
	multiPathKeySet = map[string]struct{}{
		"paths": {}, "files": {}, "targets": {}, "filepaths": {},
	}
	opaqueContainerKeySet = map[string]struct{}{
		"patch": {}, "patches": {}, "diff": {}, "edits": {}, "fileedits": {},
		"operations": {}, "changes": {}, "replacements": {},
	}
	safeScalarKeySet = map[string]struct{}{
		"targetcontent": {}, "replacementcontent": {}, "oldstring": {}, "newstring": {},
		"oldtext": {}, "newtext": {}, "content": {}, "text": {}, "contents": {},
		"data": {}, "code": {}, "replaceall": {}, "allowmultiple": {},
		"startline": {}, "endline": {}, "line": {}, "offset": {}, "limit": {},
		"pattern": {}, "query": {}, "regex": {}, "casesensitive": {}, "matchperline": {},
		"instruction": {}, "description": {}, "encoding": {}, "createifmissing": {}, "overwrite": {},
	}
	suspiciousKeyFragments = []string{
		"path", "file", "dir", "uri", "url", "dest", "target", "src", "source",
		"patch", "diff", "edit", "replace", "root", "folder", "location", "workspace", "glob", "include", "rename",
	}
)

func isJSONPrimitive(v any) bool {
	switch v.(type) {
	case nil, string, float64, bool:
		return true
	default:
		return false
	}
}

func isSuspiciousUnknownKey(nk string, v any) bool {
	if _, safe := safeScalarKeySet[nk]; safe && isJSONPrimitive(v) {
		return false
	}
	for _, frag := range suspiciousKeyFragments {
		if strings.Contains(nk, frag) {
			return true
		}
	}
	switch val := v.(type) {
	case map[string]any:
		return true
	case []any:
		for _, item := range val {
			switch item.(type) {
			case map[string]any, []any:
				return true
			}
		}
	}
	return false
}

// unmarshalObjectNoDupKeys parses a JSON object and fails closed if any top-level
// key appears more than once (preventing first-key vs last-key parser differentials).
func unmarshalObjectNoDupKeys(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	out := make(map[string]any)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, dup := out[key]; dup {
			return nil, errors.New("duplicate JSON key")
		}
		var val any
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		out[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("expected closing brace")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}
	return out, nil
}

type extractedPaths struct {
	all      []string
	posix    []string
	lex      []string
	rawCount int
}

func extractTargetPaths(tc acp.PermissionToolCall, draftRoot string) (extractedPaths, bool) {
	hasCWD := false
	var rawPaths []string

	for _, loc := range tc.Locations {
		if p := strings.TrimSpace(loc.Path); p != "" {
			rawPaths = append(rawPaths, p)
		}
	}

	if len(tc.RawInput) > 0 {
		obj, err := unmarshalObjectNoDupKeys(tc.RawInput)
		if err != nil {
			return extractedPaths{}, false
		}
		for k, v := range obj {
			nk := normalizeKey(k)
			if _, bad := opaqueContainerKeySet[nk]; bad {
				return extractedPaths{}, false
			}
			if nk == "cwd" || nk == "workingdirectory" {
				if hasCWD {
					return extractedPaths{}, false
				}
				hasCWD = true
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return extractedPaths{}, false
				}
				pCanon, lCanon, err := resolveBothPaths(strings.TrimSpace(s), draftRoot)
				if err != nil || pCanon != draftRoot || lCanon != draftRoot {
					return extractedPaths{}, false
				}
				continue
			}
			if _, ok := singlePathKeySet[nk]; ok {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return extractedPaths{}, false
				}
				rawPaths = append(rawPaths, strings.TrimSpace(s))
				continue
			}
			if _, ok := multiPathKeySet[nk]; ok {
				list, ok := v.([]any)
				if !ok || len(list) == 0 {
					return extractedPaths{}, false
				}
				for _, item := range list {
					s, ok := item.(string)
					if !ok || strings.TrimSpace(s) == "" {
						return extractedPaths{}, false
					}
					rawPaths = append(rawPaths, strings.TrimSpace(s))
				}
				continue
			}
			if isSuspiciousUnknownKey(nk, v) {
				return extractedPaths{}, false
			}
		}
	}

	if len(rawPaths) == 0 {
		return extractedPaths{}, false
	}
	out := extractedPaths{
		all:      make([]string, 0, len(rawPaths)*2),
		posix:    make([]string, 0, len(rawPaths)),
		lex:      make([]string, 0, len(rawPaths)),
		rawCount: len(rawPaths),
	}
	for _, rp := range rawPaths {
		pCanon, lCanon, err := resolveBothPaths(rp, draftRoot)
		if err != nil {
			return extractedPaths{}, false
		}
		out.posix = append(out.posix, pCanon)
		out.lex = append(out.lex, lCanon)
		out.all = append(out.all, pCanon)
		if lCanon != pCanon {
			out.all = append(out.all, lCanon)
		}
	}
	return out, true
}

// resolveBothPaths returns both the POSIX symlink-first resolution and the
// lexically cleaned resolution so any POSIX-vs-lexical parser differential
// (e.g., deep/../../.. or sub/../AGENTS.md) is checked against policy.
func resolveBothPaths(raw, base string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", os.ErrInvalid
	}
	posixCanon, err := resolvePath(raw, base)
	if err != nil {
		return "", "", err
	}
	lexInput := raw
	if !strings.HasPrefix(lexInput, "/") {
		if base == "" {
			wd, werr := os.Getwd()
			if werr != nil {
				return "", "", werr
			}
			base = wd
		}
		lexInput = filepath.Join(base, lexInput)
	}
	lexClean := filepath.Clean(lexInput)
	lexCanon, err := resolvePath(lexClean, "")
	if err != nil {
		return "", "", err
	}
	return posixCanon, lexCanon, nil
}

// resolvePath walks raw component-by-component following POSIX/Linux symlink
// semantics: symlinks are resolved BEFORE applying ".." segments, dangling
// symlinks are expanded against their canonical parent directory, and
// traversing through a non-directory file fails closed.
func resolvePath(raw, base string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", os.ErrInvalid
	}

	var cur string
	if strings.HasPrefix(raw, "/") {
		cur = "/"
	} else {
		if base == "" {
			wd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			base = wd
		}
		canonBase, err := resolveAbsolute(base)
		if err != nil {
			return "", err
		}
		cur = canonBase
	}

	return walkSegments(cur, strings.Split(raw, "/"))
}

func resolveAbsolute(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", os.ErrInvalid
	}
	if !strings.HasPrefix(p, "/") {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = wd + "/" + p
	}
	return walkSegments("/", strings.Split(p, "/"))
}

func walkSegments(cur string, segs []string) (string, error) {
	hops := 0
	for len(segs) > 0 {
		seg := segs[0]
		segs = segs[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			cur = filepath.Dir(cur)
			continue
		}

		next := filepath.Join(cur, seg)
		info, err := os.Lstat(next)
		if err != nil {
			if os.IsNotExist(err) {
				cur = next
				continue
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return "", errors.New("symlink loop detected")
			}
			target, rerr := os.Readlink(next)
			if rerr != nil {
				return "", rerr
			}
			if strings.HasPrefix(target, "/") {
				cur = "/"
			}
			targetSegs := strings.Split(target, "/")
			segs = append(targetSegs, segs...)
			continue
		}
		if !info.IsDir() && hasRemainingSegment(segs) {
			return "", os.ErrInvalid
		}
		cur = next
	}
	return filepath.Clean(cur), nil
}

func hasRemainingSegment(segs []string) bool {
	for _, s := range segs {
		if s != "" {
			return true
		}
	}
	return false
}

func isWithin(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isDraftVCS(path, draftRoot string) bool {
	rel, err := filepath.Rel(draftRoot, path)
	if err != nil {
		return true
	}
	slash := filepath.ToSlash(rel)
	return slash == ".jj" || strings.HasPrefix(slash, ".jj/") ||
		slash == ".git" || strings.HasPrefix(slash, ".git/")
}

func isDraftProtectedForWrite(path, draftRoot string) bool {
	if isDraftVCS(path, draftRoot) {
		return true
	}
	rel, err := filepath.Rel(draftRoot, path)
	if err != nil {
		return true
	}
	slash := filepath.ToSlash(rel)
	return slash == "AGENTS.md" || slash == ".gitignore"
}

var secretExtensions = map[string]struct{}{
	"key": {}, "pem": {}, "age": {}, "p12": {}, "pfx": {}, "kdbx": {}, "gpg": {},
}

func isSecretRelPath(rel string) bool {
	slash := filepath.ToSlash(filepath.Clean(rel))
	parts := strings.Split(slash, "/")
	for _, seg := range parts {
		lower := strings.ToLower(seg)
		if lower == ".ssh" || lower == ".gnupg" || strings.Contains(lower, "secret") {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(slash))
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == ".envrc" || base == ".netrc" ||
		base == ".sops.yaml" || base == ".sops.yml" || strings.Contains(base, ".sops.") {
		return true
	}
	for _, prefix := range []string{"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	trimmed := strings.TrimPrefix(base, ".")
	dotParts := strings.Split(trimmed, ".")
	start := 1
	if strings.HasPrefix(base, ".") {
		start = 0
	}
	for i := start; i < len(dotParts); i++ {
		if _, ok := secretExtensions[dotParts[i]]; ok {
			return true
		}
	}
	return false
}

const forbiddenShellChars = ";&|`$()<>~{}*?[]#!=\\"

func hasUnsafeShellChars(s string) bool {
	if strings.ContainsAny(s, forbiddenShellChars) {
		return true
	}
	for _, r := range s {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return true
		}
		if unicode.IsSpace(r) && r != ' ' && r != '\t' {
			return true
		}
	}
	return false
}

func extractCommandArgv(raw json.RawMessage, draftRoot string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	obj, err := unmarshalObjectNoDupKeys(raw)
	if err != nil {
		return nil, false
	}

	var (
		hasCmd bool
		cmdVal any
		argsV  any
		hasArg bool
		hasCWD bool
	)

	for k, v := range obj {
		nk := normalizeKey(k)
		switch nk {
		case "command", "cmd":
			if hasCmd {
				return nil, false
			}
			hasCmd = true
			cmdVal = v
		case "args":
			if hasArg {
				return nil, false
			}
			hasArg = true
			argsV = v
		case "cwd", "workingdirectory":
			if hasCWD {
				return nil, false
			}
			hasCWD = true
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, false
			}
			pCanon, lCanon, err := resolveBothPaths(strings.TrimSpace(s), draftRoot)
			if err != nil || pCanon != draftRoot || lCanon != draftRoot {
				return nil, false
			}
		default:
			// Reject env, environment, shell, script, or any unrecognized key.
			return nil, false
		}
	}

	if !hasCmd {
		return nil, false
	}

	var argv []string
	switch v := cmdVal.(type) {
	case string:
		if hasUnsafeShellChars(v) {
			return nil, false
		}
		toks, ok := splitSimpleArgs(v)
		if !ok || len(toks) == 0 {
			return nil, false
		}
		if hasArg && len(toks) != 1 {
			return nil, false
		}
		argv = toks
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok || hasUnsafeShellChars(s) || strings.ContainsAny(s, "'\"") || strings.TrimSpace(s) == "" {
				return nil, false
			}
			if strings.ContainsAny(s, " \t") && !validRegionRe.MatchString(s) {
				return nil, false
			}
			argv = append(argv, s)
		}
	default:
		return nil, false
	}

	if hasArg {
		list, ok := argsV.([]any)
		if !ok {
			return nil, false
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok || hasUnsafeShellChars(s) || strings.ContainsAny(s, "'\"") || strings.TrimSpace(s) == "" {
				return nil, false
			}
			if strings.ContainsAny(s, " \t") && !validRegionRe.MatchString(s) {
				return nil, false
			}
			argv = append(argv, s)
		}
	}

	if len(argv) == 0 {
		return nil, false
	}
	for _, a := range argv {
		if hasUnsafeShellChars(a) {
			return nil, false
		}
	}
	return argv, true
}

func splitSimpleArgs(s string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	inToken := false
	var quote rune

	for _, r := range s {
		if r == '\\' {
			return nil, false
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			inToken = true
		case ' ', '\t':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, true
}

var validRegionRe = regexp.MustCompile(`^\d+,\d+ \d+x\d+$`)

func isSafeKnitCommand(argv []string, draftRoot string) bool {
	if len(argv) < 2 || argv[0] != "knit" {
		return false
	}
	switch argv[1] {
	case "inspect":
		if len(argv) < 3 {
			return false
		}
		switch argv[2] {
		case "state":
			return len(argv) == 3
		case "ipc":
			return isSafeIPCArgs(argv[3:])
		case "shot":
			return isSafeShotArgs(argv[3:], draftRoot)
		default:
			return false
		}
	case "theme":
		if len(argv) != 3 && len(argv) != 4 {
			return false
		}
		if argv[2] != "light" && argv[2] != "dark" {
			return false
		}
		if len(argv) == 4 {
			wp := argv[3]
			if strings.HasPrefix(strings.TrimSpace(wp), "-") || strings.Contains(wp, ",") {
				return false
			}
			pCanon, lCanon, err := resolveBothPaths(wp, draftRoot)
			if err != nil {
				return false
			}
			if isSecretRelPath(pCanon) || isSecretRelPath(lCanon) {
				return false
			}
		}
		return true
	case "user":
		if len(argv) != 3 {
			return false
		}
		return argv[2] == "status" || argv[2] == "preview"
	default:
		return false
	}
}

func isSafeIPCArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return false
		}
	}
	switch args[0] {
	case "state", "reloadWidgets", "toggleTheme", "toggleBar", "toggleDrawer", "togglePrompt":
		return len(args) == 1
	case "setTheme":
		return len(args) == 2 && (args[1] == "light" || args[1] == "dark")
	default:
		return false
	}
}

func isSafeShotArgs(args []string, draftRoot string) bool {
	tmpRoot, _ := resolvePath(os.TempDir(), "")
	positionalCount := 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--bar":
			continue
		case "--region":
			if i+1 >= len(args) || !validRegionRe.MatchString(args[i+1]) {
				return false
			}
			i++
			continue
		default:
			if strings.HasPrefix(strings.TrimSpace(args[i]), "-") {
				return false
			}
			positionalCount++
			if positionalCount > 1 {
				return false
			}
			pCanon, lCanon, err := resolveBothPaths(args[i], draftRoot)
			if err != nil {
				return false
			}
			for _, canon := range []string{pCanon, lCanon} {
				if canon == draftRoot || canon == tmpRoot {
					return false
				}
				if isWithin(canon, draftRoot) {
					if isDraftProtectedForWrite(canon, draftRoot) {
						return false
					}
					continue
				}
				if !isWithin(canon, tmpRoot) {
					return false
				}
			}
		}
	}
	return true
}
