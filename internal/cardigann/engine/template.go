package engine

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/template"
	"text/template/parse"

	"github.com/dlclark/regexp2/v2"

	"github.com/datahearth/streamline/internal/cardigann"
)

// vars is a request's template data. Every value is a string, and absent is
// "" — Prowlarr's null — never Go's "<no value>", so the maps are read with
// missingkey=zero and every .Query key is pre-set (see the engine contract
// in docs/agents/cardigann.md).
type vars struct {
	config      map[string]string
	query       map[string]string
	result      map[string]string
	keywords    string
	categories  []string
	downloadURI map[string]any
	year        string
}

func (v *vars) data() map[string]any {
	d := map[string]any{
		"Config":     v.config,
		"Query":      v.query,
		"Result":     v.result,
		"Keywords":   v.keywords,
		"Categories": v.categories,
		"True":       "True",
		"False":      "",
		"Today":      map[string]string{"Year": v.year},
	}
	if v.downloadURI != nil {
		d["DownloadUri"] = v.downloadURI
	}
	return d
}

// clone copies what a search path or a row writes to, so one path's
// categories or one row's fields never leak into the next.
func (v *vars) clone() *vars {
	c := *v
	c.result = maps.Clone(v.result)
	c.categories = append([]string(nil), v.categories...)
	return &c
}

// templateMode says how a template's output is escaped. A search path and a
// $raw input URL-encode each substituted value but none of the literal text
// around it, which Go's templates have no hook for: the parse tree gets an
// extra urlencode command at the end of every action instead.
type templateMode uint8

const (
	plainText templateMode = iota
	urlEncoded
)

var templateFuncs = template.FuncMap{
	cardigann.TemplateFuncReplace: func(in, pattern, repl string) (string, error) {
		re, err := compileRE2(pattern)
		if err != nil {
			return "", err
		}
		return re.ReplaceAllString(in, repl), nil
	},
	cardigann.TemplateFuncReplaceNET: func(in, pattern, repl string) (string, error) {
		re, err := compileNET(pattern)
		if err != nil {
			return "", err
		}
		return re.Replace(in, repl, -1, -1)
	},
	cardigann.TemplateFuncJoin: func(items []string, sep string) string {
		return strings.Join(items, sep)
	},
	"urlencode": func(s string) string { return webURLEncode([]byte(s)) },
}

type templateKey struct {
	text string
	mode templateMode
}

var templateCache sync.Map // templateKey → *template.Template

func render(text string, v *vars, mode templateMode) (string, error) {
	if !strings.Contains(text, "{{") {
		return text, nil
	}
	t, err := parsed(text, mode)
	if err != nil {
		return "", err
	}
	return execute(t, text, v)
}

func execute(t *template.Template, text string, v *vars) (string, error) {
	var b strings.Builder
	if err := t.Execute(&b, v.data()); err != nil {
		return "", fmt.Errorf("template %q: %w", text, err)
	}
	return b.String(), nil
}

func parsed(text string, mode templateMode) (*template.Template, error) {
	key := templateKey{text, mode}
	if t, ok := templateCache.Load(key); ok {
		return t.(*template.Template), nil
	}
	t, err := template.New("").
		Option("missingkey=zero").
		Funcs(templateFuncs).
		Parse(text)
	if err != nil {
		return nil, fmt.Errorf("template %q: %w", text, err)
	}
	if mode == urlEncoded {
		encodeActions(t.Tree, t.Root)
	}
	cached, _ := templateCache.LoadOrStore(key, t)
	return cached.(*template.Template), nil
}

// maxBranches bounds what one path is taken apart into.
const maxBranches = 256

// renderBranches renders every form a URL's template takes up to its query,
// whatever is searched for: a condition on the settings is decided by v, any
// other goes both ways. A path that cannot be taken apart, yet names no host,
// is answered empty.
func renderBranches(text string, v *vars, mode templateMode) ([]string, error) {
	if !strings.Contains(text, "{{") {
		return []string{text}, nil
	}
	t, err := parsed(text, mode)
	if err != nil {
		return nil, err
	}
	forms, ok := v.branches(t.Root)
	if (!ok || len(forms) > maxBranches || slices.ContainsFunc(forms, choosesHost)) &&
		!v.namesHost(text) {
		return []string{""}, nil
	}
	if !ok {
		return nil, fmt.Errorf("template %q: a choice only a search decides", text)
	}
	if len(forms) > maxBranches {
		return nil, fmt.Errorf("template %q: too many conditions", text)
	}
	out := make([]string, 0, len(forms))
	for _, nodes := range forms {
		if choosesHost(nodes) {
			return nil, fmt.Errorf(
				"template %q: a choice only a search decides", text,
			)
		}
		one, err := template.New("").
			Option("missingkey=zero").
			Funcs(templateFuncs).
			AddParseTree("", &parse.Tree{Root: list(nodes)})
		if err != nil {
			return nil, fmt.Errorf("template %q: %w", text, err)
		}
		s, err := execute(one, text, v)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// namesHost reports whether a path can leave the site: it, or a setting it reads,
// holds the "//" a host comes after.
func (v *vars) namesHost(text string) bool {
	return strings.Contains(text, "//") ||
		slices.ContainsFunc(refs(configRef, text), func(name string) bool {
			return name != "sitelink" && strings.Contains(v.config[name], "//")
		})
}

func list(nodes []parse.Node) *parse.ListNode {
	return &parse.ListNode{NodeType: parse.NodeList, Nodes: nodes}
}

// branches lists the node sequences a template's list comes to, stopping past
// maxBranches. A literal '?' ends the host and path, so nothing after it counts.
// It answers false for a with or a range on anything but a plain field, or
// around a condition: what its body reads is only known during a search.
func (v *vars) branches(l *parse.ListNode) ([][]parse.Node, bool) {
	out := [][]parse.Node{nil}
	if l == nil {
		return out, true
	}
	for _, n := range l.Nodes {
		alts := [][]parse.Node{{n}}
		switch n := n.(type) {
		case *parse.TextNode:
			if bytes.IndexByte(n.Text, '?') >= 0 {
				return appendEach(out, alts), true
			}
		case *parse.IfNode:
			yes, ok := v.branches(n.List)
			no, okElse := v.branches(n.ElseList)
			if !ok || !okElse {
				return nil, false
			}
			alts = append(yes, no...)
			if val, known := v.settled(n.Pipe); known {
				alts = no
				if val {
					alts = yes
				}
			} else if onSettings(n.Pipe) {
				alts = nil
				for _, y := range yes {
					for _, e := range no {
						if len(alts) > maxBranches {
							break
						}
						b := n.BranchNode
						b.List, b.ElseList = list(y), list(e)
						alts = append(
							alts,
							[]parse.Node{&parse.IfNode{BranchNode: b}},
						)
					}
				}
			}
		case *parse.WithNode:
			no, ok := v.branches(n.ElseList)
			if !ok || !plainBlock(&n.BranchNode) {
				return nil, false
			}
			alts = v.taken(n.Pipe, alts, no)
		case *parse.RangeNode:
			no, ok := v.branches(n.ElseList)
			if !ok || !plainBlock(&n.BranchNode) {
				return nil, false
			}
			alts = append(alts, no...)
		}
		if out = appendEach(out, alts); len(out) > maxBranches {
			return out, true
		}
	}
	return out, true
}

// taken is which of a with's two ways the settings leave open.
func (v *vars) taken(cond parse.Node, yes, no [][]parse.Node) [][]parse.Node {
	val, known := v.settled(cond)
	switch {
	case !known:
		return append(yes, no...)
	case val:
		return yes
	default:
		return no
	}
}

// hostOpen matches what comes before a part of a URL that can still name its
// host, with \x00 for an action: nothing, or a scheme and no '/' after its "//".
var hostOpen = regexp.MustCompile(
	`(?i)^\s*(([a-z\x00]+:)?//[^/?#]*|https?:?/?|(https?)?\x00[^/?#]*|)$`,
)

// choosesHost reports whether one form of a URL may take its host from an and or
// an or that a search decides: the operand it answers is only known then.
func choosesHost(nodes []parse.Node) bool {
	before := ""
	for _, n := range nodes {
		if t, ok := n.(*parse.TextNode); ok {
			before += string(t.Text)
			continue
		}
		if hostOpen.MatchString(before) && chooses(n) {
			return true
		}
		before += "\x00"
	}
	return false
}

// chooses reports whether a node answers an operand of an and or an or that
// reads more than the settings.
func chooses(n parse.Node) bool {
	switch n := n.(type) {
	case *parse.ActionNode:
		return chooses(n.Pipe) && !onSettings(n.Pipe)
	case *parse.IfNode:
		return slices.ContainsFunc(n.List.Nodes, chooses) ||
			n.ElseList != nil && slices.ContainsFunc(n.ElseList.Nodes, chooses)
	case *parse.WithNode:
		return slices.ContainsFunc(n.List.Nodes, chooses)
	case *parse.RangeNode:
		return slices.ContainsFunc(n.List.Nodes, chooses)
	case *parse.PipeNode:
		return slices.ContainsFunc(n.Cmds, func(c *parse.CommandNode) bool {
			return slices.ContainsFunc(c.Args, chooses)
		})
	case *parse.IdentifierNode:
		return n.Ident == "and" || n.Ident == "or"
	}
	return false
}

// plainBlock reports whether a with or a range reads one field of the settings
// or the search, and holds no block of its own.
func plainBlock(n *parse.BranchNode) bool {
	if len(n.Pipe.Cmds) != 1 || len(n.Pipe.Cmds[0].Args) != 1 {
		return false
	}
	// Endpoints has a value for these only: a block on another would be skipped.
	f, ok := n.Pipe.Cmds[0].Args[0].(*parse.FieldNode)
	if !ok || !slices.Contains(
		[]string{"Config", "Query", "Keywords", "Categories"}, f.Ident[0],
	) {
		return false
	}
	return !slices.ContainsFunc(n.List.Nodes, func(n parse.Node) bool {
		switch n.(type) {
		case *parse.IfNode, *parse.WithNode, *parse.RangeNode:
			return true
		}
		return false
	})
}

// appendEach is every tail after every head, stopping just past maxBranches: a
// definition is read before anybody approves it, and conditions in one another
// multiply.
func appendEach(heads, tails [][]parse.Node) [][]parse.Node {
	out := make([][]parse.Node, 0, min(len(heads)*len(tails), maxBranches+1))
	for _, h := range heads {
		for _, t := range tails {
			if len(out) > maxBranches {
				return out
			}
			out = append(out, slices.Concat(h, t))
		}
	}
	return out
}

// settled reads a condition that comes out the same whatever is searched for: a
// setting, or an and, an or or a not that the settings decide.
func (v *vars) settled(n parse.Node) (val, known bool) {
	switch n := n.(type) {
	case *parse.PipeNode:
		if len(n.Decl) == 0 && len(n.Cmds) == 1 {
			return v.settled(n.Cmds[0])
		}
	case *parse.FieldNode:
		if n.Ident[0] == "Config" && len(n.Ident) == 2 {
			return v.config[n.Ident[1]] != "", true
		}
	case *parse.CommandNode:
		if len(n.Args) == 1 {
			return v.settled(n.Args[0])
		}
		fn, ok := n.Args[0].(*parse.IdentifierNode)
		if !ok {
			return false, false
		}
		switch fn.Ident {
		case "not":
			val, known = v.settled(n.Args[1])
			return !val, known && len(n.Args) == 2
		case "and", "or":
			known = true
			for _, a := range n.Args[1:] {
				one, ok := v.settled(a)
				if ok && one == (fn.Ident == "or") {
					return one, true
				}
				known = known && ok
			}
			return fn.Ident == "and", known
		}
	}
	return false, false
}

// onSettings reports whether a condition reads the settings and nothing else.
func onSettings(n parse.Node) bool {
	switch n := n.(type) {
	case *parse.PipeNode:
		return len(n.Decl) == 0 && !slices.ContainsFunc(
			n.Cmds, func(c *parse.CommandNode) bool { return !onSettings(c) },
		)
	case *parse.CommandNode:
		return !slices.ContainsFunc(
			n.Args, func(a parse.Node) bool { return !onSettings(a) },
		)
	case *parse.FieldNode:
		return slices.Contains([]string{"Config", "True", "False"}, n.Ident[0])
	case *parse.IdentifierNode, *parse.StringNode,
		*parse.NumberNode, *parse.BoolNode:
		return true
	}
	return false
}

func encodeActions(tree *parse.Tree, n parse.Node) {
	switch n := n.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, c := range n.Nodes {
			encodeActions(tree, c)
		}
	case *parse.ActionNode:
		if len(n.Pipe.Decl) > 0 {
			return
		}
		cmd := &parse.CommandNode{NodeType: parse.NodeCommand, Pos: n.Pos}
		cmd.Args = []parse.Node{
			parse.NewIdentifier("urlencode").SetTree(tree).SetPos(n.Pos),
		}
		n.Pipe.Cmds = append(n.Pipe.Cmds, cmd)
	case *parse.IfNode:
		encodeActions(tree, n.List)
		encodeActions(tree, n.ElseList)
	case *parse.RangeNode:
		encodeActions(tree, n.List)
		encodeActions(tree, n.ElseList)
	case *parse.WithNode:
		encodeActions(tree, n.List)
		encodeActions(tree, n.ElseList)
	}
}

// webURLEncode is .NET's WebUtility.UrlEncode over already-encoded bytes:
// letters, digits and -_.!*() pass, a space becomes '+', everything else
// %XX in upper case.
func webURLEncode(b []byte) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for _, c := range b {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			strings.IndexByte("-_.!*()", c) >= 0:
			out.WriteByte(c)
		case c == ' ':
			out.WriteByte('+')
		default:
			out.WriteByte('%')
			out.WriteByte(hex[c>>4])
			out.WriteByte(hex[c&15])
		}
	}
	return out.String()
}

var (
	re2Cache sync.Map // pattern → *regexp.Regexp
	netCache sync.Map // pattern → *regexp2.Regexp
)

func compileRE2(pattern string) (*regexp.Regexp, error) {
	if re, ok := re2Cache.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	re2Cache.Store(pattern, re)
	return re, nil
}

// compileNET compiles a pattern the converter tagged for regexp2, with the
// match timeout the backtracking engine needs against a hostile page.
func compileNET(pattern string) (*regexp2.Regexp, error) {
	if re, ok := netCache.Load(pattern); ok {
		return re.(*regexp2.Regexp), nil
	}
	re, err := regexp2.Compile(pattern, regexp2.None)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = regexTimeout
	netCache.Store(pattern, re)
	return re, nil
}
