// Command protogen generates the PWA's wire types (web/src/protocol.gen.ts)
// from the Go package internal/protocol, which is their source of truth.
// It reads the package's source with go/ast:
//
//   - every frame in frameTable becomes a TS interface tagged by its "t",
//     and the frames of each side a union (ClientFrame, ServerFrame);
//   - every struct those frames reach becomes an interface: JSON tag names,
//     omitempty fields optional, embedded structs extended;
//   - every named string type with constants becomes an enum: a const array
//     (MESSAGE_STATES) and its union type (MessageState);
//   - the EventType constants, whose "// Data: X" comments name their data,
//     become the Event union;
//   - a type whose doc has a line "protogen:root" is generated even though no
//     frame reaches it (REST bodies, e.g. SessionPage), as a type only: no
//     runtime spec, since nothing validates a REST body and the first
//     screen's JS budget would pay for one;
//   - the types a client receives get runtime field specs (SCHEMAS) for the
//     generic validator in web/src/protocol.ts.
//
// A field's TS type can be overridden with a `ts:"…"` struct tag: a type or a
// union of enum names ("AnswerResult|QueueResult"), with a trailing "?" to
// make the field optional on the client. Output follows source order, so it
// is deterministic.
//
// Run by go generate in internal/protocol.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

func main() {
	dir := flag.String("dir", ".", "directory of the protocol package")
	out := flag.String("out", "", "file to write (default stdout)")
	flag.Parse()
	src, err := generate(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "protogen:", err)
		os.Exit(1)
	}
	if *out == "" {
		os.Stdout.Write(src)
		return
	}
	if err := os.WriteFile(*out, src, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "protogen:", err)
		os.Exit(1)
	}
}

// pkg is what protogen knows of the protocol package, in source order.
type pkg struct {
	types  map[string]*ast.TypeSpec
	docs   map[string]string
	order  []string // type names in declaration order
	enums  map[string][]string
	events []event
	frames []frame
	roots  []string // types marked "protogen:root"
}

type event struct {
	name  string // TS interface name, e.g. AgentUpsertedEvent
	value string // e.g. "agent.upserted"
	data  string // type of Data, e.g. Agent
}

type frame struct {
	name       string // Go type, e.g. HelloFrame
	tag        string // "t", e.g. "hello"
	fromClient bool
}

func parse(dir string) (*pkg, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	p := &pkg{types: map[string]*ast.TypeSpec{}, docs: map[string]string{}, enums: map[string][]string{}}
	fset := token.NewFileSet()
	for _, n := range names {
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range gd.Specs {
				if err := p.addSpec(gd, s); err != nil {
					return nil, err
				}
			}
		}
	}
	if len(p.frames) == 0 {
		return nil, errors.New("no frameTable found")
	}
	return p, nil
}

func (p *pkg) addSpec(gd *ast.GenDecl, s ast.Spec) error {
	switch s := s.(type) {
	case *ast.TypeSpec:
		doc := s.Doc
		if doc == nil && len(gd.Specs) == 1 {
			doc = gd.Doc
		}
		text := doc.Text()
		if strings.Contains(text, "protogen:root\n") {
			text = strings.Replace(text, "protogen:root\n", "", 1)
			p.roots = append(p.roots, s.Name.Name)
		}
		p.types[s.Name.Name] = s
		p.docs[s.Name.Name] = text
		p.order = append(p.order, s.Name.Name)
	case *ast.ValueSpec:
		if gd.Tok == token.CONST {
			return p.addConst(s)
		}
		if len(s.Names) == 1 && s.Names[0].Name == "frameTable" && len(s.Values) == 1 {
			return p.addFrames(s.Values[0])
		}
	}
	return nil
}

// addConst records a typed string constant as an enum value (and an
// EventType constant as an event).
func (p *pkg) addConst(s *ast.ValueSpec) error {
	typ, ok := s.Type.(*ast.Ident)
	if !ok || len(s.Values) != 1 {
		return nil
	}
	lit, ok := s.Values[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return err
	}
	p.enums[typ.Name] = append(p.enums[typ.Name], v)
	if typ.Name == "EventType" {
		data, ok := strings.CutPrefix(strings.TrimSpace(s.Comment.Text()), "Data: ")
		if !ok {
			return fmt.Errorf("event type %s has no // Data: comment", s.Names[0].Name)
		}
		name := strings.TrimPrefix(s.Names[0].Name, "Type") + "Event"
		p.events = append(p.events, event{name: name, value: v, data: data})
	}
	return nil
}

// addFrames reads frameTable's rows: reflect.TypeFor[F](): {"tag", fromClient, …}.
func (p *pkg) addFrames(x ast.Expr) error {
	lit, ok := x.(*ast.CompositeLit)
	if !ok {
		return errors.New("frameTable is not a composite literal")
	}
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			return errors.New("frameTable row is not key: value")
		}
		call, _ := kv.Key.(*ast.CallExpr)
		var idx *ast.IndexExpr
		if call != nil {
			idx, _ = call.Fun.(*ast.IndexExpr)
		}
		row, _ := kv.Value.(*ast.CompositeLit)
		if idx == nil || row == nil || len(row.Elts) < 2 {
			return errors.New("frameTable row is not reflect.TypeFor[F](): {tag, fromClient, …}")
		}
		name, _ := idx.Index.(*ast.Ident)
		tagLit, _ := row.Elts[0].(*ast.BasicLit)
		side, _ := row.Elts[1].(*ast.Ident)
		if name == nil || tagLit == nil || side == nil {
			return errors.New("frameTable row has an unexpected shape")
		}
		tag, err := strconv.Unquote(tagLit.Value)
		if err != nil {
			return err
		}
		p.frames = append(p.frames, frame{name: name.Name, tag: tag, fromClient: side.Name == "true"})
	}
	return nil
}

// field is one JSON field of a struct.
type field struct {
	doc      string
	name     string // JSON name
	ts       string // TS type
	spec     string // validator spec: string|number|boolean|<enum>|<struct>, "[]" suffix for arrays, "|" for unions
	optional bool
}

// fieldsOf is struct name's JSON fields and the structs it embeds.
func (p *pkg) fieldsOf(name string) (fields []field, embeds []string, err error) {
	ts, ok := p.types[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown type %s", name)
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return nil, nil, fmt.Errorf("%s is not a struct", name)
	}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			id, ok := f.Type.(*ast.Ident)
			if !ok {
				return nil, nil, fmt.Errorf("%s embeds a non-local type", name)
			}
			embeds = append(embeds, id.Name)
			continue
		}
		var tag reflect.StructTag
		if f.Tag != nil {
			s, err := strconv.Unquote(f.Tag.Value)
			if err != nil {
				return nil, nil, err
			}
			tag = reflect.StructTag(s)
		}
		jsonName, opts, _ := strings.Cut(tag.Get("json"), ",")
		if !f.Names[0].IsExported() || jsonName == "-" {
			continue
		}
		if jsonName == "" {
			return nil, nil, fmt.Errorf("%s.%s has no json name", name, f.Names[0].Name)
		}
		fd := field{doc: f.Doc.Text(), name: jsonName, optional: slices.Contains(strings.Split(opts, ","), "omitempty")}
		if o := tag.Get("ts"); o != "" {
			o, fd.optional = strings.CutSuffix(o, "?")
			fd.optional = fd.optional || slices.Contains(strings.Split(opts, ","), "omitempty")
			fd.spec = o
			fd.ts = strings.ReplaceAll(o, "|", " | ")
		} else if fd.ts, fd.spec, err = p.typeOf(f.Type); err != nil {
			return nil, nil, fmt.Errorf("%s.%s: %w", name, f.Names[0].Name, err)
		}
		if isTime(f.Type) {
			fd.doc = strings.TrimSpace(fd.doc + "\nRFC 3339 timestamp.")
		}
		fields = append(fields, fd)
	}
	return fields, embeds, nil
}

// typeOf maps a Go field type to its TS type and validator spec.
func (p *pkg) typeOf(x ast.Expr) (ts, spec string, err error) {
	switch x := x.(type) {
	case *ast.Ident:
		switch x.Name {
		case "string":
			return "string", "string", nil
		case "bool":
			return "boolean", "boolean", nil
		case "int", "int32", "int64", "uint", "uint32", "uint64", "float32", "float64":
			return "number", "number", nil
		}
		if _, ok := p.types[x.Name]; ok {
			return x.Name, x.Name, nil
		}
	case *ast.SelectorExpr:
		if isTime(x) {
			return "string", "string", nil
		}
	case *ast.StarExpr:
		return p.typeOf(x.X)
	case *ast.ArrayType:
		if x.Len == nil {
			ts, spec, err := p.typeOf(x.Elt)
			return ts + "[]", spec + "[]", err
		}
	}
	return "", "", fmt.Errorf("unsupported type %T", x)
}

// isTime: x is time.Time or *time.Time.
func isTime(x ast.Expr) bool {
	if st, ok := x.(*ast.StarExpr); ok {
		x = st.X
	}
	sel, ok := x.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pk, ok := sel.X.(*ast.Ident)
	return ok && pk.Name == "time" && sel.Sel.Name == "Time"
}

// isEnum: a named string type with constants.
func (p *pkg) isEnum(name string) bool {
	_, ok := p.enums[name]
	return ok
}

// reach adds the structs reachable from name (itself included) to seen.
// With flat, a struct that is only embedded is not added itself (the
// validator sees its fields in the embedding struct's spec).
func (p *pkg) reach(name string, seen map[string]bool, flat bool) error {
	if seen[name] || p.isEnum(name) || name == "Event" {
		return nil
	}
	seen[name] = true
	fields, err := p.flatFields(name)
	if !flat {
		var embeds []string
		fields, embeds, err = p.fieldsOf(name)
		for _, e := range embeds {
			if err == nil {
				err = p.reach(e, seen, flat)
			}
		}
	}
	if err != nil {
		return err
	}
	for _, f := range fields {
		for _, s := range strings.Split(f.spec, "|") {
			s = strings.TrimSuffix(s, "[]")
			if _, ok := p.types[s]; ok {
				if err := p.reach(s, seen, flat); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func generate(dir string) ([]byte, error) {
	p, err := parse(dir)
	if err != nil {
		return nil, err
	}
	all, received := map[string]bool{}, map[string]bool{}
	var roots []string
	for _, f := range p.frames {
		roots = append(roots, f.name)
		if !f.fromClient {
			if err := p.reach(f.name, received, true); err != nil {
				return nil, err
			}
		}
	}
	for _, e := range p.events {
		roots = append(roots, e.data)
		if err := p.reach(e.data, received, true); err != nil {
			return nil, err
		}
	}
	roots = append(roots, p.roots...)
	for _, r := range roots {
		if err := p.reach(r, all, false); err != nil {
			return nil, err
		}
	}
	tags := map[string]string{}
	for _, f := range p.frames {
		tags[f.name] = f.tag
	}

	var b bytes.Buffer
	b.WriteString("// Code generated by cmd/protogen from internal/protocol. DO NOT EDIT.\n")
	b.WriteString("// Run `go generate ./internal/protocol` after changing the Go types.\n")
	for _, name := range p.order {
		if !p.isEnum(name) {
			continue
		}
		b.WriteString("\n")
		writeDoc(&b, "", p.docs[name])
		fmt.Fprintf(&b, "export const %s = [%s] as const;\n", enumConst(name), quoteList(p.enums[name]))
		fmt.Fprintf(&b, "export type %s = (typeof %s)[number];\n", name, enumConst(name))
	}
	for _, name := range p.order {
		switch {
		case name == "Event":
			if err := p.writeEvents(&b); err != nil {
				return nil, err
			}
		case all[name]:
			fields, embeds, err := p.fieldsOf(name)
			if err != nil {
				return nil, err
			}
			b.WriteString("\n")
			writeDoc(&b, "", p.docs[name])
			fmt.Fprintf(&b, "export interface %s ", name)
			if len(embeds) > 0 {
				fmt.Fprintf(&b, "extends %s ", strings.Join(embeds, ", "))
			}
			b.WriteString("{\n")
			if t, ok := tags[name]; ok {
				fmt.Fprintf(&b, "  t: %q;\n", t)
			}
			for _, f := range fields {
				writeDoc(&b, "  ", f.doc)
				opt := ""
				if f.optional {
					opt = "?"
				}
				fmt.Fprintf(&b, "  %s%s: %s;\n", f.name, opt, f.ts)
			}
			b.WriteString("}\n")
		}
	}
	var client, server []string
	for _, f := range p.frames {
		if f.fromClient {
			client = append(client, f.name)
		} else {
			server = append(server, f.name)
		}
	}
	fmt.Fprintf(&b, "\nexport type ClientFrame = %s;\n", strings.Join(client, " | "))
	fmt.Fprintf(&b, "export type ServerFrame = %s;\n", strings.Join(server, " | "))
	if err := p.writeSchemas(&b, received, server); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// writeEvents writes the Event union: one interface per EventType constant,
// with Event's other JSON fields as their common base.
func (p *pkg) writeEvents(b *bytes.Buffer) error {
	ts := p.types["Event"]
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return errors.New("Event is not a struct")
	}
	b.WriteString("\n")
	writeDoc(b, "", p.docs["Event"])
	b.WriteString("interface EventBase {\n")
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 || !f.Names[0].IsExported() {
			continue
		}
		if id, ok := f.Type.(*ast.Ident); ok && id.Name == "EventType" {
			continue // the discriminant
		}
		if _, ok := f.Type.(*ast.SelectorExpr); ok {
			continue // Data (json.RawMessage), typed per event
		}
		tsType, _, err := p.typeOf(f.Type)
		if err != nil {
			return fmt.Errorf("Event.%s: %w", f.Names[0].Name, err)
		}
		if f.Tag == nil {
			return fmt.Errorf("Event.%s has no json tag", f.Names[0].Name)
		}
		s, err := strconv.Unquote(f.Tag.Value)
		if err != nil {
			return fmt.Errorf("Event.%s: %w", f.Names[0].Name, err)
		}
		name, _, _ := strings.Cut(reflect.StructTag(s).Get("json"), ",")
		fmt.Fprintf(b, "  %s: %s;\n", name, tsType)
	}
	b.WriteString("}\n")
	var names []string
	for _, e := range p.events {
		fmt.Fprintf(b, "export interface %s extends EventBase {\n  type: %q;\n  data: %s;\n}\n", e.name, e.value, e.data)
		names = append(names, e.name)
	}
	fmt.Fprintf(b, "export type Event = %s;\n", strings.Join(names, " | "))
	return nil
}

// writeSchemas writes the runtime field specs of the types a client
// receives (received), and the enums and lookup tables they use.
func (p *pkg) writeSchemas(b *bytes.Buffer, received map[string]bool, server []string) error {
	var body bytes.Buffer
	enums := map[string]bool{}
	var wire []string
	for _, name := range p.order {
		if !received[name] {
			continue
		}
		wire = append(wire, name)
		fields, err := p.flatFields(name)
		if err != nil {
			return err
		}
		fmt.Fprintf(&body, "  %s: {", name)
		for i, f := range fields {
			if i > 0 {
				body.WriteString(",")
			}
			spec := f.spec
			for _, s := range strings.Split(spec, "|") {
				if s = strings.TrimSuffix(s, "[]"); p.isEnum(s) {
					enums[s] = true
				}
			}
			if f.optional {
				spec += "?"
			}
			fmt.Fprintf(&body, " %s: %q", f.name, spec)
		}
		if len(fields) > 0 {
			body.WriteString(" ")
		}
		body.WriteString("},\n")
	}

	b.WriteString("\n// ---- Runtime specs for the validator in protocol.ts ------------------------\n")
	b.WriteString("// A spec is string, number, boolean, an enum or a type below; \"[]\" marks an\n")
	b.WriteString("// array, \"|\" a union, a trailing \"?\" an optional field (absent or null).\n\n")
	b.WriteString("/** The types a client receives, by name. */\nexport interface Wire {\n")
	for _, n := range wire {
		fmt.Fprintf(b, "  %s: %s;\n", n, n)
	}
	b.WriteString("}\n")
	b.WriteString("export const SCHEMAS: Readonly<Record<keyof Wire, Readonly<Record<string, string>>>> = {\n")
	b.Write(body.Bytes())
	b.WriteString("};\n")
	b.WriteString("export const ENUMS: Readonly<Record<string, readonly string[]>> = {\n")
	for _, name := range p.order {
		if enums[name] {
			fmt.Fprintf(b, "  %s: %s,\n", name, enumConst(name))
		}
	}
	b.WriteString("};\n")
	var data []string
	for _, e := range p.events {
		data = append(data, strconv.Quote(e.data))
	}
	b.WriteString("/** The type of each event's data. */\n")
	fmt.Fprintf(b, "export const EVENT_DATA: Readonly<Partial<Record<string, %s>>> = {\n", strings.Join(uniq(data), " | "))
	for _, e := range p.events {
		fmt.Fprintf(b, "  %q: %q,\n", e.value, e.data)
	}
	b.WriteString("};\n")
	var frames []string
	for _, n := range server {
		frames = append(frames, strconv.Quote(n))
	}
	b.WriteString("/** The type of each server frame, by its \"t\". */\n")
	fmt.Fprintf(b, "export const SERVER_FRAMES: Readonly<Partial<Record<string, %s>>> = {\n", strings.Join(frames, " | "))
	for _, f := range p.frames {
		if !f.fromClient {
			fmt.Fprintf(b, "  %s: %q,\n", f.tag, f.name)
		}
	}
	b.WriteString("};\n")
	return nil
}

// flatFields is name's fields with those of the structs it embeds first.
func (p *pkg) flatFields(name string) ([]field, error) {
	fields, embeds, err := p.fieldsOf(name)
	if err != nil {
		return nil, err
	}
	var out []field
	for _, e := range embeds {
		ef, err := p.flatFields(e)
		if err != nil {
			return nil, err
		}
		out = append(out, ef...)
	}
	return append(out, fields...), nil
}

// enumConst is the const array of enum name: MessageState → MESSAGE_STATES.
func enumConst(name string) string {
	var b strings.Builder
	for i, r := range name {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	s := b.String()
	if strings.HasSuffix(s, "S") || strings.HasSuffix(s, "X") || strings.HasSuffix(s, "CH") || strings.HasSuffix(s, "SH") {
		return s + "ES"
	}
	return s + "S"
}

func quoteList(vs []string) string {
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = strconv.Quote(v)
	}
	return strings.Join(q, ", ")
}

func uniq(vs []string) []string {
	var out []string
	for _, v := range vs {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// writeDoc writes a Go doc comment as a JSDoc comment.
func writeDoc(b *bytes.Buffer, indent, doc string) {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return
	}
	lines := strings.Split(doc, "\n")
	if len(lines) == 1 {
		fmt.Fprintf(b, "%s/** %s */\n", indent, strings.ReplaceAll(lines[0], "*/", "*\\/"))
		return
	}
	fmt.Fprintf(b, "%s/**\n", indent)
	for _, l := range lines {
		l = strings.ReplaceAll(l, "*/", "*\\/")
		if l == "" {
			fmt.Fprintf(b, "%s *\n", indent)
		} else {
			fmt.Fprintf(b, "%s * %s\n", indent, l)
		}
	}
	fmt.Fprintf(b, "%s */\n", indent)
}
