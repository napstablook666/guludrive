package app

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"guludrive/core"
)

const (
	davDefaultTimeout = int64(3600)
	davMaxTimeout     = int64(86400)
	davXMLBodyLimit   = int64(4 << 20)
)

// davLock is an immutable snapshot of an exclusive write lock on a logical VFS
// path. Refresh returns a new snapshot rather than mutating a shared pointer so
// concurrent PROPFIND lockdiscovery reads never race with LOCK/UNLOCK.
type davLock struct {
	Token   string
	Path    string
	Depth   string
	Owner   string
	Timeout int64
	Expires time.Time
}

func (l davLock) covers(p string) bool {
	if l.Path == p {
		return true
	}
	if l.Depth != "infinity" {
		return false
	}
	if l.Path == "/" {
		return strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, l.Path+"/")
}

type davLockTable struct {
	mu    sync.Mutex
	locks map[string]davLock
}

func newDAVLockTable() *davLockTable {
	return &davLockTable{locks: map[string]davLock{}}
}

func (t *davLockTable) pruneLocked(now time.Time) {
	for token, l := range t.locks {
		if !l.Expires.After(now) {
			delete(t.locks, token)
		}
	}
}

func (t *davLockTable) locksCovering(path string) []davLock {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now())
	var out []davLock
	for _, l := range t.locks {
		if l.covers(path) {
			out = append(out, l)
		}
	}
	return out
}

func (t *davLockTable) tokenActiveOn(token, path string) bool {
	token = strings.Trim(token, "<>")
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now())
	l, ok := t.locks[token]
	return ok && l.covers(path)
}

func newDAVLockToken() string {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		n := uint64(time.Now().UnixNano())
		for i := 0; i < 8; i++ {
			b[i] = byte(n >> (8 * i))
			b[8+i] = byte(n >> (4 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return "opaquelocktoken:" + s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func (t *davLockTable) create(path, depth string, timeout int64, owner string) davLock {
	l := davLock{
		Token:   newDAVLockToken(),
		Path:    path,
		Depth:   depth,
		Owner:   owner,
		Timeout: timeout,
		Expires: time.Now().Add(time.Duration(timeout) * time.Second),
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now())
	t.locks[l.Token] = l
	return l
}

func (t *davLockTable) refresh(token string, timeout int64) (davLock, bool) {
	token = strings.Trim(strings.TrimSpace(token), "<>")
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now())
	l, ok := t.locks[token]
	if !ok {
		return davLock{}, false
	}
	l.Timeout = timeout
	l.Expires = time.Now().Add(time.Duration(timeout) * time.Second)
	t.locks[token] = l
	return l, true
}

func (t *davLockTable) remove(token string) {
	token = strings.Trim(strings.TrimSpace(token), "<>")
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.locks, token)
}

func (t *davLockTable) removeTree(root string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prefix := strings.TrimSuffix(root, "/") + "/"
	for token, l := range t.locks {
		if l.Path == root || strings.HasPrefix(l.Path, prefix) {
			delete(t.locks, token)
		}
	}
}

func (t *davLockTable) moveTree(src, dst string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	srcPrefix := strings.TrimSuffix(src, "/") + "/"
	out := make(map[string]davLock, len(t.locks))
	for token, l := range t.locks {
		if l.Path == src {
			l.Path = dst
		} else if strings.HasPrefix(l.Path, srcPrefix) {
			l.Path = strings.TrimSuffix(dst, "/") + strings.TrimPrefix(l.Path, src)
		}
		out[token] = l
	}
	t.locks = out
}

func parseDAVTimeout(header string) int64 {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if strings.EqualFold(part, "Infinite") {
			return davMaxTimeout
		}
		if len(part) > 7 && strings.EqualFold(part[:7], "Second-") {
			if n, err := strconv.ParseInt(strings.TrimSpace(part[7:]), 10, 64); err == nil && n > 0 {
				return min(max(n, 60), davMaxTimeout)
			}
		}
	}
	return davDefaultTimeout
}

type davIfCondition struct {
	negate bool
	token  string // state token URI without <>, or entity-tag without []
	isEtag bool
}

type davIfList struct {
	tag   string // "" for untagged lists, URI string for tagged lists
	conds []davIfCondition
}

// parseDAVIfHeader implements RFC 4918 section 10.4 list/condition grammar and
// also accepts bare state-token/ETag conditions emitted by several WebDAV clients
// (for example `If: <opaquelocktoken:...>` or `If: ["etag"]` without parentheses).
func parseDAVIfHeader(s string) ([]davIfList, error) {
	i, n := 0, len(s)
	skipWS := func() {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
			i++
		}
	}
	parseCondition := func() (davIfCondition, error) {
		negate := false
		if strings.HasPrefix(s[i:], "Not") && i+3 < n && (s[i+3] == ' ' || s[i+3] == '\t') {
			negate = true
			i += 3
			skipWS()
		}
		if i >= n {
			return davIfCondition{}, core.ErrInvalid
		}
		switch s[i] {
		case '<':
			end := strings.IndexByte(s[i+1:], '>')
			if end < 0 {
				return davIfCondition{}, core.ErrInvalid
			}
			cond := davIfCondition{negate: negate, token: s[i+1 : i+1+end]}
			i += end + 2
			return cond, nil
		case '[':
			end := strings.IndexByte(s[i+1:], ']')
			if end < 0 {
				return davIfCondition{}, core.ErrInvalid
			}
			cond := davIfCondition{negate: negate, token: s[i+1 : i+1+end], isEtag: true}
			i += end + 2
			return cond, nil
		default:
			return davIfCondition{}, core.ErrInvalid
		}
	}
	parseList := func() ([]davIfCondition, error) {
		i++ // consume '('
		conds := make([]davIfCondition, 0, 2)
		for {
			skipWS()
			if i >= n {
				return nil, core.ErrInvalid
			}
			if s[i] == ')' {
				i++
				if len(conds) == 0 {
					return nil, core.ErrInvalid
				}
				return conds, nil
			}
			cond, err := parseCondition()
			if err != nil {
				return nil, err
			}
			conds = append(conds, cond)
		}
	}
	// parseBareList consumes conditions until the next tagged list `<tag> (`
	// or end of input.
	parseBareList := func() ([]davIfCondition, error) {
		conds := make([]davIfCondition, 0, 2)
		for {
			skipWS()
			if i >= n {
				break
			}
			if s[i] == '<' {
				end := strings.IndexByte(s[i+1:], '>')
				if end < 0 {
					return nil, core.ErrInvalid
				}
				after := i + end + 2
				for after < n && (s[after] == ' ' || s[after] == '\t') {
					after++
				}
				if after < n && s[after] == '(' {
					break // next tagged list begins
				}
			}
			cond, err := parseCondition()
			if err != nil {
				return nil, err
			}
			conds = append(conds, cond)
		}
		if len(conds) == 0 {
			return nil, core.ErrInvalid
		}
		return conds, nil
	}

	lists := make([]davIfList, 0, 2)
	for {
		skipWS()
		if i >= n {
			break
		}
		switch s[i] {
		case '<':
			end := strings.IndexByte(s[i+1:], '>')
			if end < 0 {
				return nil, core.ErrInvalid
			}
			tag := s[i+1 : i+1+end]
			after := i + end + 2
			probe := after
			for probe < n && (s[probe] == ' ' || s[probe] == '\t') {
				probe++
			}
			if probe < n && s[probe] == '(' {
				i = after
				count := 0
				for {
					skipWS()
					if i >= n || s[i] != '(' {
						break
					}
					conds, err := parseList()
					if err != nil {
						return nil, err
					}
					lists = append(lists, davIfList{tag: tag, conds: conds})
					count++
				}
				if count == 0 {
					return nil, core.ErrInvalid
				}
				continue
			}
			conds, err := parseBareList()
			if err != nil {
				return nil, err
			}
			lists = append(lists, davIfList{conds: conds})
		case '(':
			conds, err := parseList()
			if err != nil {
				return nil, err
			}
			lists = append(lists, davIfList{conds: conds})
		case '[', 'N':
			conds, err := parseBareList()
			if err != nil {
				return nil, err
			}
			lists = append(lists, davIfList{conds: conds})
		default:
			return nil, core.ErrInvalid
		}
	}
	if len(lists) == 0 {
		return nil, core.ErrInvalid
	}
	return lists, nil
}

func (s *Server) evalDAVIfList(r *http.Request, conds []davIfCondition, path string) bool {
	for _, cond := range conds {
		ok := false
		if cond.isEtag {
			if entry, err := s.fs.Stat(r.Context(), path); err == nil {
				ok = strings.Trim(cond.token, `"`) == strings.Trim(entry.ETag(), `"`)
			}
		} else {
			ok = s.davLocks.tokenActiveOn(cond.token, path)
		}
		if cond.negate {
			ok = !ok
		}
		if !ok {
			return false
		}
	}
	return true
}

func anyDAVListMatches(groups [][]davIfCondition, eval func([]davIfCondition) bool) bool {
	for _, conds := range groups {
		if eval(conds) {
			return true
		}
	}
	return false
}

func (s *Server) tokenSubmittedFor(headerIf, token, logicalPath string) bool {
	if headerIf == "" {
		return false
	}
	lists, err := parseDAVIfHeader(headerIf)
	if err != nil {
		return strings.Contains(headerIf, "<"+token+">")
	}
	for _, list := range lists {
		if list.tag != "" {
			u, err := url.Parse(list.tag)
			if err != nil {
				continue
			}
			lp, err := davPath(u.Path)
			if err != nil || lp != logicalPath {
				continue
			}
		}
		for _, cond := range list.conds {
			if !cond.negate && !cond.isEtag && strings.Trim(cond.token, "<>") == token {
				return true
			}
		}
	}
	return false
}

// checkDAVPreconditions validates the RFC 4918 If header and, for mutating
// methods, active write locks. It returns true when the handler may proceed.
func (s *Server) checkDAVPreconditions(w http.ResponseWriter, r *http.Request, p string) bool {
	headerIf := strings.Join(r.Header.Values("If"), " ")
	if headerIf != "" {
		lists, err := parseDAVIfHeader(headerIf)
		if err != nil {
			httpError(w, r, http.StatusBadRequest)
			return false
		}
		var untagged [][]davIfCondition
		tagged := map[string][][]davIfCondition{}
		taggedOrder := []string{}
		for _, list := range lists {
			if list.tag == "" {
				untagged = append(untagged, list.conds)
				continue
			}
			u, err := url.Parse(list.tag)
			if err != nil || u.User != nil {
				httpError(w, r, http.StatusBadRequest)
				return false
			}
			tp, err := davPath(u.Path)
			if err != nil {
				httpError(w, r, http.StatusBadRequest)
				return false
			}
			if _, exists := tagged[tp]; !exists {
				taggedOrder = append(taggedOrder, tp)
			}
			tagged[tp] = append(tagged[tp], list.conds)
		}
		// Untagged lists apply to Request-URI unless tagged lists name it.
		if len(untagged) > 0 {
			if _, isTagged := tagged[p]; !isTagged {
				if !anyDAVListMatches(untagged, func(c []davIfCondition) bool { return s.evalDAVIfList(r, c, p) }) {
					httpError(w, r, http.StatusPreconditionFailed)
					return false
				}
			}
		}
		for _, tp := range taggedOrder {
			if !anyDAVListMatches(tagged[tp], func(c []davIfCondition) bool { return s.evalDAVIfList(r, c, tp) }) {
				httpError(w, r, http.StatusPreconditionFailed)
				return false
			}
		}
	}

	switch r.Method {
	case "PUT", "DELETE", "MKCOL", "MOVE", "COPY", "PROPPATCH":
		targets := []string{p}
		if r.Method == "MOVE" || r.Method == "COPY" {
			if u, err := url.Parse(r.Header.Get("Destination")); err == nil {
				if dst, err := davPath(u.Path); err == nil {
					duplicate := false
					for _, existing := range targets {
						if existing == dst {
							duplicate = true
						}
					}
					if !duplicate {
						targets = append(targets, dst)
					}
				}
			}
		}
		lockTokenHeader := strings.Trim(strings.TrimSpace(r.Header.Get("Lock-Token")), "<>")
		for _, target := range targets {
			for _, l := range s.davLocks.locksCovering(target) {
				if s.tokenSubmittedFor(headerIf, l.Token, target) {
					continue
				}
				if lockTokenHeader != "" && lockTokenHeader == l.Token {
					continue
				}
				httpError(w, r, http.StatusLocked)
				return false
			}
		}
	}
	return true
}

func validXMLLocalName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if r != '_' && !unicode.IsLetter(r) {
				return false
			}
			continue
		}
		if r != '_' && r != '-' && r != '.' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// xmlInner collects inner XML tokens of start until its matching end element,
// rejecting DTD/directive nodes so external entities can never be expanded.
func xmlInner(dec *xml.Decoder) (string, error) {
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	depth := 1
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", core.ErrInvalid
			}
			return "", err
		}
		switch t := tok.(type) {
		case xml.Directive:
			return "", core.ErrInvalid
		case xml.StartElement:
			depth++
			if err := enc.EncodeToken(t); err != nil {
				return "", err
			}
		case xml.EndElement:
			depth--
			if depth == 0 {
				if err := enc.Flush(); err != nil {
					return "", err
				}
				return buf.String(), nil
			}
			if err := enc.EncodeToken(t); err != nil {
				return "", err
			}
		default:
			if err := enc.EncodeToken(t); err != nil {
				return "", err
			}
		}
	}
}

func parseDAVLockInfo(body []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	seenRoot := false
	owner := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", core.ErrInvalid
		}
		switch t := tok.(type) {
		case xml.Directive:
			return "", core.ErrInvalid
		case xml.StartElement:
			if !seenRoot {
				seenRoot = true
				if t.Name.Local != "lockinfo" {
					return "", core.ErrInvalid
				}
				continue
			}
			if t.Name.Local == "owner" {
				inner, err := xmlInner(dec)
				if err != nil {
					return "", err
				}
				if len(owner) < 65536 {
					owner = inner
				}
			}
		}
	}
	if !seenRoot {
		return "", core.ErrInvalid
	}
	return owner, nil
}

func xmlText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func davActivelockXML(l davLock) string {
	var b strings.Builder
	b.WriteString("<D:activelock><D:locktype><D:write/></D:locktype><D:lockscope><D:exclusive/></D:lockscope><D:depth>")
	b.WriteString(xmlText(l.Depth))
	b.WriteString("</D:depth>")
	if l.Owner != "" {
		b.WriteString("<D:owner>")
		b.WriteString(l.Owner)
		b.WriteString("</D:owner>")
	}
	b.WriteString("<D:timeout>Second-")
	b.WriteString(strconv.FormatInt(l.Timeout, 10))
	b.WriteString("</D:timeout><D:locktoken><D:href>")
	b.WriteString(xmlText(l.Token))
	b.WriteString("</D:href></D:locktoken></D:activelock>")
	return b.String()
}

func writeDAVLock(w http.ResponseWriter, status int, l davLock) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Lock-Token", "<"+l.Token+">")
	w.Header().Set("Timeout", "Second-"+strconv.FormatInt(l.Timeout, 10))
	body := `<?xml version="1.0" encoding="utf-8"?><D:prop xmlns:D="DAV:"><D:lockdiscovery>` + davActivelockXML(l) + `</D:lockdiscovery></D:prop>`
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (s *Server) handleDAVLock(w http.ResponseWriter, r *http.Request, p string) {
	body, err := readBody(w, r, davXMLBodyLimit)
	if err != nil {
		httpError(w, r, errorStatus(err))
		return
	}
	timeout := parseDAVTimeout(r.Header.Get("Timeout"))
	headerIf := strings.Join(r.Header.Values("If"), " ")

	if len(bytes.TrimSpace(body)) == 0 {
		// RFC 4918 section 9.10.2: empty-body LOCK refreshes an existing lock.
		// First try explicit state tokens from the If header.
		lists, parseErr := parseDAVIfHeader(headerIf)
		if parseErr == nil {
			for _, list := range lists {
				for _, cond := range list.conds {
					if cond.isEtag || cond.negate || strings.EqualFold(cond.token, "DAV:no-lock") {
						continue
					}
					if refreshed, ok := s.davLocks.refresh(cond.token, timeout); ok {
						writeDAVLock(w, http.StatusOK, refreshed)
						return
					}
				}
			}
		}
		httpError(w, r, http.StatusPreconditionFailed)
		return
	}

	owner, err := parseDAVLockInfo(body)
	if err != nil {
		httpError(w, r, http.StatusBadRequest)
		return
	}
	depth := "infinity"
	switch d := strings.TrimSpace(r.Header.Get("Depth")); {
	case d == "" || strings.EqualFold(d, "infinity"):
		depth = "infinity"
	case d == "0":
		depth = "0"
	default:
		httpError(w, r, http.StatusBadRequest)
		return
	}

	existing := s.davLocks.locksCovering(p)
	if len(existing) > 0 {
		allSubmitted := true
		for _, l := range existing {
			if !s.tokenSubmittedFor(headerIf, l.Token, p) {
				allSubmitted = false
				break
			}
		}
		if !allSubmitted {
			httpError(w, r, http.StatusLocked)
			return
		}
		for _, l := range existing {
			s.davLocks.remove(l.Token)
		}
	}

	_, statErr := s.fs.Stat(r.Context(), p)
	lockNull := errors.Is(statErr, core.ErrNotFound)
	if statErr != nil && !lockNull {
		apiFailure(w, statErr)
		return
	}
	l := s.davLocks.create(p, depth, timeout, owner)
	status := http.StatusOK
	if lockNull {
		status = http.StatusCreated
	}
	writeDAVLock(w, status, l)
}

func (s *Server) handleDAVUnlock(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.Header.Get("Lock-Token"))
	if token == "" {
		httpError(w, r, http.StatusBadRequest)
		return
	}
	s.davLocks.remove(token)
	w.WriteHeader(http.StatusNoContent)
}
