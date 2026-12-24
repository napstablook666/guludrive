package app

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"guludrive/core"
)

const davPropsSchema = `CREATE TABLE IF NOT EXISTS dav_props (
 path TEXT NOT NULL, namespace TEXT NOT NULL, name TEXT NOT NULL,
 value TEXT NOT NULL DEFAULT '', updated INTEGER NOT NULL,
 PRIMARY KEY(path, namespace, name))`

type davPropPatchOp struct {
	remove bool
	name   xml.Name
	inner  string
}

func (s *Server) ensureDAVProps(ctx context.Context) error {
	if s.db == nil {
		return core.ErrInvalid
	}
	s.davPropsMu.Lock()
	defer s.davPropsMu.Unlock()
	_, err := s.db.ExecContext(ctx, davPropsSchema)
	return err
}

// getDAVPropsBatch loads dead properties for many logical paths in chunks so
// large directory PROPFIND listings do not issue one SQL query per entry.
func (s *Server) getDAVPropsBatch(ctx context.Context, paths []string) (map[string]map[xml.Name]string, error) {
	result := make(map[string]map[xml.Name]string, len(paths))
	if len(paths) == 0 || s.db == nil {
		return result, nil
	}
	if err := s.ensureDAVProps(ctx); err != nil {
		return nil, err
	}
	s.davPropsMu.Lock()
	defer s.davPropsMu.Unlock()
	for start := 0; start < len(paths); start += 400 {
		end := min(start+400, len(paths))
		chunk := paths[start:end]
		var b strings.Builder
		b.WriteString("SELECT path, namespace, name, value FROM dav_props WHERE path IN (")
		args := make([]any, 0, len(chunk))
		for i, p := range chunk {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteByte('?')
			args = append(args, p)
		}
		b.WriteByte(')')
		rows, err := s.db.QueryContext(ctx, b.String(), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path, ns, name, value string
			if err := rows.Scan(&path, &ns, &name, &value); err != nil {
				rows.Close()
				return nil, err
			}
			if result[path] == nil {
				result[path] = map[xml.Name]string{}
			}
			result[path][xml.Name{Space: ns, Local: name}] = value
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return result, nil
}

func (s *Server) applyDAVPropPatch(ctx context.Context, path string, ops []davPropPatchOp) error {
	if err := s.ensureDAVProps(ctx); err != nil {
		return err
	}
	s.davPropsMu.Lock()
	defer s.davPropsMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	for _, op := range ops {
		if !op.remove && (op.name.Space == "DAV:" || op.name.Space == "") {
			switch op.name.Local {
			case "resourcetype", "getetag", "creationdate", "getcontentlength", "getcontenttype", "lockdiscovery", "supportedlock":
				continue
			}
		}
		if op.remove {
			_, err = tx.ExecContext(ctx, `DELETE FROM dav_props WHERE path=? AND namespace=? AND name=?`, path, op.name.Space, op.name.Local)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO dav_props(path,namespace,name,value,updated) VALUES(?,?,?,?,?)
 ON CONFLICT(path,namespace,name) DO UPDATE SET value=excluded.value, updated=excluded.updated`, path, op.name.Space, op.name.Local, op.inner, now)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) deleteDAVPropsTree(ctx context.Context, path string) {
	if s.db == nil {
		return
	}
	s.davPropsMu.Lock()
	defer s.davPropsMu.Unlock()
	prefix := strings.TrimSuffix(path, "/") + "/"
	_, _ = s.db.ExecContext(ctx, `DELETE FROM dav_props WHERE path=? OR substr(path,1,?)=?`, path, utf8.RuneCountInString(prefix), prefix)
}

func (s *Server) moveDAVPropsTree(ctx context.Context, src, dst string) {
	if s.db == nil {
		return
	}
	s.davPropsMu.Lock()
	defer s.davPropsMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	dstPrefix := strings.TrimSuffix(dst, "/") + "/"
	if _, err = tx.ExecContext(ctx, `DELETE FROM dav_props WHERE path=? OR substr(path,1,?)=?`, dst, utf8.RuneCountInString(dstPrefix), dstPrefix); err != nil {
		return
	}
	srcPrefix := strings.TrimSuffix(src, "/") + "/"
	srcPrefixChars := utf8.RuneCountInString(srcPrefix)
	if _, err = tx.ExecContext(ctx,
		`UPDATE OR REPLACE dav_props SET path=CASE WHEN path=? THEN ? ELSE ? || '/' || substr(path, ?) END WHERE path=? OR substr(path,1,?)=?`,
		src, dst, strings.TrimSuffix(dst, "/"), srcPrefixChars+1, src, srcPrefixChars, srcPrefix); err != nil {
		return
	}
	_ = tx.Commit()
}

func writeDAXmlTag(b *bytes.Buffer, name xml.Name, inner string) {
	b.WriteByte('<')
	if name.Space == "DAV:" {
		b.WriteString("D:")
	}
	b.WriteString(name.Local)
	if name.Space != "" && name.Space != "DAV:" {
		b.WriteString(` xmlns="`)
		b.WriteString(xmlText(name.Space))
		b.WriteByte('"')
	}
	if inner == "" {
		b.WriteString("/>")
		return
	}
	b.WriteByte('>')
	b.WriteString(inner)
	b.WriteString("</")
	if name.Space == "DAV:" {
		b.WriteString("D:")
	}
	b.WriteString(name.Local)
	b.WriteByte('>')
}

func writeDAXmlPropStat(b *bytes.Buffer, names []xml.Name, values map[xml.Name]string, includeValues bool, status string) {
	if len(names) == 0 {
		return
	}
	b.WriteString("<D:propstat><D:prop>")
	for _, n := range names {
		inner := ""
		if includeValues {
			inner = values[n]
		}
		writeDAXmlTag(b, n, inner)
	}
	b.WriteString("</D:prop><D:status>")
	b.WriteString(status)
	b.WriteString("</D:status></D:propstat>")
}

func davHref(p string, isDir bool) string {
	out := davMount
	if p != "/" {
		out += p
	}
	if isDir && !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return xmlText((&url.URL{Path: out}).EscapedPath())
}

func isLiveDAVProp(space, local string) bool {
	if space != "DAV:" && space != "" {
		return false
	}
	switch local {
	case "resourcetype", "creationdate", "getlastmodified", "getcontentlength", "getcontenttype", "getetag", "displayname", "lockdiscovery", "supportedlock":
		return true
	}
	return false
}

var davAllPropNames = []xml.Name{
	{Space: "DAV:", Local: "creationdate"},
	{Space: "DAV:", Local: "displayname"},
	{Space: "DAV:", Local: "getcontentlength"},
	{Space: "DAV:", Local: "getcontenttype"},
	{Space: "DAV:", Local: "getetag"},
	{Space: "DAV:", Local: "getlastmodified"},
	{Space: "DAV:", Local: "lockdiscovery"},
	{Space: "DAV:", Local: "resourcetype"},
	{Space: "DAV:", Local: "supportedlock"},
}

func liveDAVPropValue(e core.Entry, local string, locks []davLock) string {
	switch local {
	case "resourcetype":
		if e.IsDir {
			return "<D:collection/>"
		}
		return ""
	case "creationdate":
		return xmlText(e.ModTime.UTC().Format(time.RFC3339))
	case "getlastmodified":
		return xmlText(e.ModTime.UTC().Format(http.TimeFormat))
	case "getcontentlength":
		return strconv.FormatInt(e.Size, 10)
	case "getcontenttype":
		if e.IsDir {
			return "httpd/unix-directory"
		}
		if e.ContentType != "" {
			return xmlText(e.ContentType)
		}
		return "application/octet-stream"
	case "getetag":
		return xmlText(e.ETag())
	case "displayname":
		if e.Path == "/" {
			return "/"
		}
		return xmlText(e.Name)
	case "lockdiscovery":
		var b strings.Builder
		for _, l := range locks {
			b.WriteString(davActivelockXML(l))
		}
		return b.String()
	case "supportedlock":
		return "<D:lockentry><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry>"
	}
	return ""
}

func readPropChildNames(dec *xml.Decoder, parent xml.Name) ([]xml.Name, error) {
	var names []xml.Name
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, core.ErrInvalid
		}
		switch c := tok.(type) {
		case xml.Directive:
			return nil, core.ErrInvalid
		case xml.StartElement:
			if _, err := xmlInner(dec); err != nil {
				return nil, err
			}
			if !validXMLLocalName(c.Name.Local) {
				return nil, core.ErrInvalid
			}
			names = append(names, xml.Name{Space: c.Name.Space, Local: c.Name.Local})
		case xml.EndElement:
			if c.Name == parent {
				return names, nil
			}
		}
	}
}

func parseDAVPropfind(body []byte) (mode string, names []xml.Name, err error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "allprop", nil, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	depth := 0
	seenRoot := false
	for {
		tok, terr := dec.Token()
		if terr != nil {
			if errors.Is(terr, io.EOF) {
				break
			}
			return "", nil, core.ErrInvalid
		}
		switch t := tok.(type) {
		case xml.Directive:
			return "", nil, core.ErrInvalid
		case xml.StartElement:
			depth++
			if !seenRoot {
				seenRoot = true
				if t.Name.Local != "propfind" {
					return "", nil, core.ErrInvalid
				}
				continue
			}
			if depth != 2 {
				continue
			}
			switch t.Name.Local {
			case "allprop":
				if mode != "" {
					return "", nil, core.ErrInvalid
				}
				mode = "allprop"
			case "propname":
				if mode != "" {
					return "", nil, core.ErrInvalid
				}
				mode = "propname"
			case "prop":
				if mode != "" && mode != "prop" {
					return "", nil, core.ErrInvalid
				}
				mode = "prop"
				childNames, err := readPropChildNames(dec, t.Name)
				if err != nil {
					return "", nil, err
				}
				names = append(names, childNames...)
				depth--
			case "include":
				childNames, err := readPropChildNames(dec, t.Name)
				if err != nil {
					return "", nil, err
				}
				names = append(names, childNames...)
				depth--
			}
		case xml.EndElement:
			depth--
		}
	}
	if !seenRoot || mode == "" {
		return "", nil, core.ErrInvalid
	}
	return mode, names, nil
}

func readPropPatchChildren(dec *xml.Decoder, parent xml.Name, remove bool, ops *[]davPropPatchOp) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return core.ErrInvalid
		}
		switch c := tok.(type) {
		case xml.Directive:
			return core.ErrInvalid
		case xml.StartElement:
			inner, err := xmlInner(dec)
			if err != nil {
				return err
			}
			if !validXMLLocalName(c.Name.Local) {
				return core.ErrInvalid
			}
			*ops = append(*ops, davPropPatchOp{remove: remove, name: xml.Name{Space: c.Name.Space, Local: c.Name.Local}, inner: inner})
		case xml.EndElement:
			if c.Name == parent {
				return nil
			}
		}
	}
}

func parsePropPatchSet(dec *xml.Decoder, setName xml.Name, remove bool) ([]davPropPatchOp, error) {
	depth := 1
	var ops []davPropPatchOp
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, core.ErrInvalid
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, core.ErrInvalid
		case xml.StartElement:
			depth++
			if depth == 2 && t.Name.Local == "prop" {
				if err := readPropPatchChildren(dec, t.Name, remove, &ops); err != nil {
					return nil, err
				}
				depth--
			}
		case xml.EndElement:
			depth--
			if depth == 0 {
				if t.Name != setName {
					return nil, core.ErrInvalid
				}
				return ops, nil
			}
		}
	}
}

func (s *Server) handleDAVProppatch(w http.ResponseWriter, r *http.Request, p string) {
	body, err := readBody(w, r, davXMLBodyLimit)
	if err != nil {
		httpError(w, r, errorStatus(err))
		return
	}
	ops, err := parseDAVPropupdate(body)
	if err != nil {
		httpError(w, r, http.StatusBadRequest)
		return
	}
	if err := s.applyDAVPropPatch(r.Context(), p, ops); err != nil {
		apiFailure(w, err)
		return
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>`)
	b.WriteString(davHref(p, strings.HasSuffix(r.URL.Path, "/")))
	b.WriteString(`</D:href>`)
	names := make([]xml.Name, 0, len(ops))
	seen := map[xml.Name]bool{}
	for _, op := range ops {
		if !seen[op.name] {
			seen[op.name] = true
			names = append(names, op.name)
		}
	}
	writeDAXmlPropStat(&b, names, nil, false, "HTTP/1.1 200 OK")
	b.WriteString(`</D:response></D:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Content-Security-Policy", dataCSP)
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write(b.Bytes())
}

func (s *Server) davEntriesForPropfind(ctx context.Context, p string, depth int) ([]core.Entry, error) {
	root, err := s.fs.Stat(ctx, p)
	if err != nil {
		return nil, err
	}
	out := []core.Entry{root}
	if !root.IsDir || depth == 0 {
		return out, nil
	}
	children, err := s.fs.ReadDir(ctx, p)
	if err != nil {
		return nil, err
	}
	out = append(out, children...)
	if depth == 1 {
		return out, nil
	}
	stack := make([]string, 0, len(children))
	for _, child := range children {
		if child.IsDir {
			stack = append(stack, child.Path)
		}
	}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		children, err := s.fs.ReadDir(ctx, cur)
		if err != nil {
			return nil, err
		}
		out = append(out, children...)
		for _, child := range children {
			if child.IsDir {
				stack = append(stack, child.Path)
			}
		}
	}
	return out, nil
}

func (s *Server) handleDAVPropfind(w http.ResponseWriter, r *http.Request, p string) {
	body, err := readBody(w, r, davXMLBodyLimit)
	if err != nil {
		httpError(w, r, errorStatus(err))
		return
	}
	mode, names, err := parseDAVPropfind(body)
	if err != nil {
		httpError(w, r, http.StatusBadRequest)
		return
	}
	depth := -1
	switch d := strings.TrimSpace(r.Header.Get("Depth")); {
	case d == "0":
		depth = 0
	case d == "1":
		depth = 1
	case d == "" || strings.EqualFold(d, "infinity"):
		depth = -1
	default:
		httpError(w, r, http.StatusBadRequest)
		return
	}
	entries, err := s.davEntriesForPropfind(r.Context(), p, depth)
	if err != nil {
		httpError(w, r, errorStatus(err))
		return
	}

	// Only consult SQLite for stored dead properties when the request could use
	// them, keeping standard live-property PROPFINDs metadata-only.
	needDead := mode != "prop"
	if mode == "prop" {
		for _, n := range names {
			if !isLiveDAVProp(n.Space, n.Local) {
				needDead = true
				break
			}
		}
	}
	var dead map[string]map[xml.Name]string
	if needDead && s.db != nil {
		paths := make([]string, 0, len(entries))
		for _, e := range entries {
			paths = append(paths, e.Path)
		}
		dead, err = s.getDAVPropsBatch(r.Context(), paths)
		if err != nil {
			apiFailure(w, err)
			return
		}
	}

	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
	for _, e := range entries {
		stored := dead[e.Path]
		locks := s.davLocks.locksCovering(e.Path)

		lookup := func(n xml.Name) (string, bool) {
			local := n.Local
			ns := n.Space
			if ns == "" && isLiveDAVProp("", local) {
				ns = "DAV:"
			}
			if isLiveDAVProp(ns, local) {
				live := liveDAVPropValue(e, local, locks)
				if (local == "getlastmodified" || local == "displayname") && stored != nil {
					if override, ok := stored[xml.Name{Space: "DAV:", Local: local}]; ok {
						return override, true
					}
				}
				return live, true
			}
			if stored != nil {
				v, ok := stored[xml.Name{Space: n.Space, Local: n.Local}]
				return v, ok
			}
			return "", false
		}

		b.WriteString("<D:response><D:href>")
		b.WriteString(davHref(e.Path, e.IsDir))
		b.WriteString("</D:href>")

		switch mode {
		case "prop":
			values := make(map[xml.Name]string, len(names))
			found := make([]xml.Name, 0, len(names))
			missing := make([]xml.Name, 0)
			seenMissing := map[xml.Name]bool{}
			for _, n := range names {
				key := n
				if isLiveDAVProp(key.Space, key.Local) {
					key.Space = "DAV:"
				}
				if _, done := values[key]; done || seenMissing[key] {
					continue
				}
				if v, ok := lookup(n); ok {
					values[key] = v
					found = append(found, key)
				} else {
					seenMissing[key] = true
					missing = append(missing, key)
				}
			}
			writeDAXmlPropStat(&b, found, values, true, "HTTP/1.1 200 OK")
			writeDAXmlPropStat(&b, missing, nil, false, "HTTP/1.1 404 Not Found")
		case "allprop", "propname":
			values := make(map[xml.Name]string, len(davAllPropNames)+len(stored))
			all := make([]xml.Name, 0, len(davAllPropNames)+len(stored))
			for _, n := range davAllPropNames {
				values[n] = liveDAVPropValue(e, n.Local, locks)
				all = append(all, n)
			}
			extra := make([]xml.Name, 0, len(stored))
			for k := range stored {
				if isLiveDAVProp(k.Space, k.Local) {
					continue
				}
				extra = append(extra, k)
				if _, exists := values[k]; !exists {
					values[k] = stored[k]
				}
			}
			sortDAVPropNames(extra)
			all = append(all, extra...)
			if mode == "allprop" {
				seenInc := make(map[xml.Name]bool, len(all))
				for _, k := range all {
					seenInc[k] = true
				}
				for _, n := range names {
					key := n
					if isLiveDAVProp(key.Space, key.Local) {
						key.Space = "DAV:"
					}
					if seenInc[key] {
						continue
					}
					if v, ok := lookup(n); ok {
						seenInc[key] = true
						values[key] = v
						all = append(all, key)
					}
				}
			}
			writeDAXmlPropStat(&b, all, values, mode == "allprop", "HTTP/1.1 200 OK")
		}
		b.WriteString("</D:response>")
	}
	b.WriteString("</D:multistatus>")

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Content-Security-Policy", dataCSP)
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write(b.Bytes())
}

func sortDAVPropNames(names []xml.Name) {
	// Insertion sort keeps small property sets allocation-free and deterministic.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0; j-- {
			a, b := names[j-1], names[j]
			if a.Space < b.Space || (a.Space == b.Space && a.Local <= b.Local) {
				break
			}
			names[j-1], names[j] = b, a
		}
	}
}

func parseDAVPropupdate(body []byte) ([]davPropPatchOp, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	depth := 0
	seenRoot := false
	var ops []davPropPatchOp
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, core.ErrInvalid
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, core.ErrInvalid
		case xml.StartElement:
			depth++
			if !seenRoot {
				seenRoot = true
				if t.Name.Local != "propertyupdate" {
					return nil, core.ErrInvalid
				}
				continue
			}
			if depth == 2 && (t.Name.Local == "set" || t.Name.Local == "remove") {
				remove := t.Name.Local == "remove"
				groupOps, err := parsePropPatchSet(dec, t.Name, remove)
				if err != nil {
					return nil, err
				}
				ops = append(ops, groupOps...)
				depth--
			}
		case xml.EndElement:
			depth--
		}
	}
	if !seenRoot {
		return nil, core.ErrInvalid
	}
	return ops, nil
}
