package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/breml/rootcerts/embedded"
	"github.com/pelletier/go-toml/v2"
)

const (
	tracePathDefault = "/mnt/onboard/.adds/plato/opds_trace.log"
	errorPathDefault = "/mnt/onboard/.adds/plato/opds_error.txt"
	settingsName     = "Settings.toml"
	userAgent        = "Plato-OPDS/0.1.0"
)

type server struct {
	Name              string `toml:"name"`
	URL               string `toml:"url"`
	Username          string `toml:"username"`
	Password          string `toml:"password"`
	CACertificateFile string `toml:"ca-certificate-file"`
}

type settings struct {
	Servers                  map[string]server `toml:"servers"`
	PreferredFileTypes       []string          `toml:"preferred-file-types"`
	UseServerNameDirectories bool              `toml:"use-server-name-directories"`
	OrganizeByFileType       bool              `toml:"organize-by-file-type"`
	Organization             map[string]string `toml:"organization"`
	configDir                string
}

func defaultSettings() settings {
	return settings{
		Servers:                  map[string]server{},
		PreferredFileTypes:       []string{"application/epub+zip"},
		UseServerNameDirectories: true,
		OrganizeByFileType:       true,
		Organization: map[string]string{
			"epub": "Books",
			"cbz":  "Comics",
			"pdf":  "Documents",
		},
	}
}

type feed struct {
	Entries []entry `xml:"entry"`
	Links   []link  `xml:"link"`
}

type entry struct {
	Title     string   `xml:"title"`
	ID        string   `xml:"id"`
	Authors   []author `xml:"author"`
	Published string   `xml:"published"`
	Links     []link   `xml:"link"`
}

type author struct {
	Name string `xml:"name"`
}

type link struct {
	Rel       string `xml:"rel,attr"`
	Href      string `xml:"href,attr"`
	MediaType string `xml:"type,attr"`
}

type event struct {
	Type    string        `json:"type"`
	Message string        `json:"message,omitempty"`
	Enable  *bool         `json:"enable,omitempty"`
	Path    string        `json:"path,omitempty"`
	Query   string        `json:"query,omitempty"`
	SortBy  []interface{} `json:"sortBy,omitempty"`
	Info    interface{}   `json:"info,omitempty"`
}

type inputLine struct {
	text string
	err  error
}

type searchResponse struct {
	Type    string            `json:"type"`
	Results []json.RawMessage `json:"results"`
}

type localDocument struct {
	Info       map[string]json.RawMessage
	Identifier string
	File       fileInfo
	ReaderInfo json.RawMessage
}

type fileInfo struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Size int64  `json:"size"`
}

type readerState struct {
	Opened      string `json:"opened"`
	CurrentPage int    `json:"currentPage"`
	PagesCount  int    `json:"pagesCount"`
	Finished    bool   `json:"finished"`
	Dithered    bool   `json:"dithered"`
}

type documentInfo struct {
	Title      string      `json:"title"`
	Author     string      `json:"author"`
	Year       string      `json:"year"`
	Identifier string      `json:"identifier"`
	Added      string      `json:"added"`
	File       fileInfo    `json:"file"`
	Reader     readerState `json:"reader"`
}

type download struct {
	Entry entry
	Link  link
	Ext   string
	Path  string
}

type serverHTTPClients struct {
	public    *http.Client
	customCA  *http.Client
	serverURL *url.URL
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return ""
}

func sameOrigin(a, b *url.URL) bool {
	return a != nil && b != nil && strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func (c *serverHTTPClients) forURL(target *url.URL) *http.Client {
	if c.customCA != nil && sameOrigin(c.serverURL, target) {
		return c.customCA
	}
	return c.public
}

var output = json.NewEncoder(os.Stdout)

func emit(e event) error { return output.Encode(e) }

func notify(message string) { _ = emit(event{Type: "notify", Message: message}) }

func trace(message string) {
	path := os.Getenv("PLATO_OPDS_TRACE")
	if path == "" {
		path = tracePathDefault
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format("15:04:05"), message)
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("15:04:05"), message)
}

func errorPath() string {
	if p := os.Getenv("PLATO_OPDS_ERROR"); p != "" {
		return p
	}
	return errorPathDefault
}

func recordError(message string) {
	p := errorPath()
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	_ = os.WriteFile(p, []byte(message+"\n"), 0644)
}

func loadSettings() (settings, error) {
	path := os.Getenv("PLATO_OPDS_SETTINGS")
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return settings{}, err
		}
		path = filepath.Join(filepath.Dir(exe), settingsName)
	}
	trace("loading settings from " + path)
	s := defaultSettings()
	data, err := os.ReadFile(path)
	if err != nil {
		return settings{}, fmt.Errorf("can't read settings %s: %w", path, err)
	}
	if err := toml.Unmarshal(data, &s); err != nil {
		return settings{}, fmt.Errorf("can't parse settings %s: %w", path, err)
	}
	s.configDir = filepath.Dir(path)
	if s.Servers == nil {
		s.Servers = map[string]server{}
	}
	trace(fmt.Sprintf("settings loaded (%d servers)", len(s.Servers)))
	return s, nil
}

func safeStem(identifier string) string {
	identifier = strings.TrimPrefix(identifier, "urn:uuid:")
	var b strings.Builder
	for _, r := range identifier {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func safeTitleStem(title, identifier string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.TrimSpace(title) {
		if r < 32 || strings.ContainsRune(`\/:*?"<>|`, r) {
			space = b.Len() > 0
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	stem := strings.TrimRight(strings.TrimSpace(b.String()), ". ")
	if stem == "" {
		stem = safeStem(identifier)
	}
	if stem == "" {
		return ""
	}
	// Keep filenames readable while adding a stable suffix to distinguish books
	// with the same title. OPDS identifiers often end in a useful numeric ID.
	id := safeStem(identifier)
	if id != "" {
		if i := strings.LastIndexAny(id, "_-"); i >= 0 && i+1 < len(id) {
			id = id[i+1:]
		}
		if len(id) > 24 {
			id = id[len(id)-24:]
		}
		stem += " [" + id + "]"
	}
	return stem
}

func safeDirectoryName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.NewReplacer("/", "_", `\`, "_", ":", "_").Replace(name)
	name = strings.TrimRight(name, ". ")
	if name == "" || name == "." || name == ".." {
		return "server"
	}
	return name
}

func extensionFor(mediaType string) string {
	switch mediaType {
	case "application/epub+zip":
		return "epub"
	case "application/x-cbz":
		return "cbz"
	case "application/pdf":
		return "pdf"
	case "application/x-mobipocket-ebook", "application/vnd.amazon.ebook":
		return "mobi"
	}
	_, subtype, ok := strings.Cut(mediaType, "/")
	if !ok {
		return "bin"
	}
	subtype = strings.TrimPrefix(subtype, "x-")
	if i := strings.IndexByte(subtype, '+'); i >= 0 {
		subtype = subtype[:i]
	}
	var b strings.Builder
	for _, r := range subtype {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "bin"
	}
	return b.String()
}

func isAcquisition(rel string) bool { return rel == "http://opds-spec.org/acquisition" }

func resolve(base *url.URL, href string) (*url.URL, error) {
	u, err := url.Parse(href)
	if err != nil {
		return nil, err
	}
	return base.ResolveReference(u), nil
}

func request(ctx context.Context, clients *serverHTTPClients, target *url.URL, credentials server) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	username := credentials.Username
	if username == "" {
		username = "admin"
	}
	origin, originErr := url.Parse(credentials.URL)
	if credentials.Password != "" && originErr == nil && sameOrigin(origin, target) {
		req.SetBasicAuth(username, credentials.Password)
	}
	resp, err := clients.forURL(target).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return resp, nil
}

func newHTTPClients(cfgDir string, instance server) (*serverHTTPClients, error) {
	serverURL, err := url.Parse(instance.URL)
	if err != nil || serverURL.Hostname() == "" {
		return nil, fmt.Errorf("invalid server URL %q", instance.URL)
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM([]byte(embedded.MozillaCACertificatesPEM())) {
		return nil, fmt.Errorf("could not load embedded public CA roots")
	}
	publicTransport := http.DefaultTransport.(*http.Transport).Clone()
	publicTransport.TLSClientConfig = &tls.Config{RootCAs: roots}
	publicClient := &http.Client{Transport: publicTransport, Timeout: 15 * time.Second}
	clients := &serverHTTPClients{public: publicClient, serverURL: serverURL}
	if instance.CACertificateFile != "" {
		caPath := instance.CACertificateFile
		if !filepath.IsAbs(caPath) {
			caPath = filepath.Join(cfgDir, caPath)
		}
		caPEM, err := os.ReadFile(caPath)
		if err != nil {
			return nil, fmt.Errorf("read per-server CA certificate %s: %w", caPath, err)
		}
		customRoots := roots.Clone()
		if !customRoots.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("no PEM certificates found in per-server CA file %s", caPath)
		}
		customTransport := http.DefaultTransport.(*http.Transport).Clone()
		customTransport.TLSClientConfig = &tls.Config{RootCAs: customRoots}
		customClient := &http.Client{Transport: customTransport, Timeout: 15 * time.Second}
		customClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) > 0 && !sameOrigin(serverURL, req.URL) {
				return fmt.Errorf("refusing redirect outside configured server origin %s", serverURL.Host)
			}
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		}
		clients.customCA = customClient
	}
	return clients, nil
}

func fetchFeed(ctx context.Context, clients *serverHTTPClients, base *url.URL, href string, credentials server) (feed, error) {
	target, err := resolve(base, href)
	if err != nil {
		return feed{}, err
	}
	resp, err := request(ctx, clients, target, credentials)
	if err != nil {
		return feed{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return feed{}, err
	}
	var result feed
	if err := xml.Unmarshal(data, &result); err != nil {
		return feed{}, err
	}
	return result, nil
}

func parsePublished(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func progressMessage(completed, total int) string {
	if total < 1 {
		total = 1
	}
	if completed > total {
		completed = total
	}
	return fmt.Sprintf("Downloaded %d of %d books (%d%%)", completed, total, completed*100/total)
}

func reportProgress(completed, total int) {
	if total > 0 && completed < total && completed*4/total > (completed-1)*4/total {
		notify(progressMessage(completed, total))
	}
}

func acquireLock() (func(), bool, error) {
	path := "/tmp/plato-opds.lock"
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			_, writeErr := fmt.Fprintf(f, "%d\n", os.Getpid())
			closeErr := f.Close()
			if writeErr != nil {
				_ = os.Remove(path)
				return nil, false, writeErr
			}
			if closeErr != nil {
				_ = os.Remove(path)
				return nil, false, closeErr
			}
			return func() { _ = os.Remove(path) }, true, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false, err
		}
		contents, readErr := os.ReadFile(path)
		if readErr == nil {
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(contents)))
			if parseErr == nil {
				if _, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid)); statErr == nil {
					return nil, false, nil
				}
			}
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
	}
	return nil, false, fmt.Errorf("could not acquire sync lock")
}

func readStdinLines() <-chan inputLine {
	lines := make(chan inputLine)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		for scanner.Scan() {
			lines <- inputLine{text: scanner.Text()}
		}
		if err := scanner.Err(); err != nil {
			lines <- inputLine{err: err}
		}
	}()
	return lines
}

func waitForNetwork(ctx context.Context, wifi bool, lines <-chan inputLine) error {
	if !wifi {
		notify("Establishing a network connection.")
		enable := true
		if err := emit(event{Type: "setWifi", Enable: &enable}); err != nil {
			return err
		}
	} else {
		notify("Waiting for the network to come up.")
	}
	select {
	case <-ctx.Done():
		trace("signal received while waiting for network")
		return context.Canceled
	case result := <-lines:
		if result.err != nil {
			return result.err
		}
		if strings.TrimSpace(result.text) == "" {
			notify("Wi-Fi connection failed or timed out.")
			return nil
		}
		trace(fmt.Sprintf("network input: %s", strings.TrimSpace(result.text)))
		notify("Network event received; fetching catalog.")
		return nil
	}
}

func searchLibrary(ctx context.Context, path string, lines <-chan inputLine) ([]localDocument, error) {
	if err := emit(event{Type: "search", Path: path, Query: "", SortBy: []interface{}{"added", false}}); err != nil {
		return nil, err
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-timer.C:
			return nil, fmt.Errorf("timed out waiting for Plato's library search response")
		case line, ok := <-lines:
			if !ok {
				return nil, fmt.Errorf("Plato closed the hook input before returning library search results")
			}
			if line.err != nil {
				return nil, line.err
			}
			var response searchResponse
			if err := json.Unmarshal([]byte(line.text), &response); err != nil {
				trace("ignoring non-JSON input while waiting for library search")
				continue
			}
			if response.Type != "search" {
				trace("ignoring non-search input while waiting for library search: " + response.Type)
				continue
			}
			documents := make([]localDocument, 0, len(response.Results))
			for _, raw := range response.Results {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					trace("skipping malformed local library search result: " + err.Error())
					continue
				}
				var doc localDocument
				doc.Info = fields
				_ = json.Unmarshal(fields["identifier"], &doc.Identifier)
				_ = json.Unmarshal(fields["file"], &doc.File)
				doc.ReaderInfo = fields["readerInfo"]
				if doc.Identifier != "" && doc.File.Path != "" {
					documents = append(documents, doc)
				}
			}
			return documents, nil
		}
	}
}

func buildDownloads(cfg settings, savePath, instancePath string, entries []entry) ([]download, error) {
	results := make([]download, 0, len(entries))
	for _, item := range entries {
		var chosen *link
		for _, preferred := range cfg.PreferredFileTypes {
			for i := range item.Links {
				if isAcquisition(item.Links[i].Rel) && item.Links[i].MediaType == preferred {
					chosen = &item.Links[i]
					break
				}
			}
			if chosen != nil {
				break
			}
		}
		if chosen == nil {
			trace("skipping entry without a preferred acquisition link: " + item.Title)
			continue
		}
		stem := safeTitleStem(item.Title, item.ID)
		if stem == "" {
			trace("skipping entry with empty identifier: " + item.Title)
			continue
		}
		ext := extensionFor(chosen.MediaType)
		dir := savePath
		if cfg.UseServerNameDirectories {
			dir = instancePath
		}
		if cfg.OrganizeByFileType {
			if folder, ok := cfg.Organization[ext]; ok && folder != "" {
				dir = filepath.Join(dir, folder)
				if err := os.MkdirAll(dir, 0755); err != nil {
					return nil, fmt.Errorf("create directory %s: %w", dir, err)
				}
			}
		}
		path := filepath.Join(dir, stem+"."+ext)
		results = append(results, download{Entry: item, Link: *chosen, Ext: ext, Path: path})
	}
	return results, nil
}

func documentKey(identifier, kind string) string { return identifier + "\x00" + kind }

func localDocumentsByID(documents []localDocument) map[string][]localDocument {
	indexed := make(map[string][]localDocument, len(documents))
	for _, doc := range documents {
		indexed[documentKey(doc.Identifier, doc.File.Kind)] = append(indexed[documentKey(doc.Identifier, doc.File.Kind)], doc)
	}
	return indexed
}

func setStringField(fields map[string]json.RawMessage, key, value string) bool {
	if value == "" {
		return false
	}
	var current string
	_ = json.Unmarshal(fields[key], &current)
	if current == value {
		return false
	}
	encoded, _ := json.Marshal(value)
	fields[key] = encoded
	return true
}

func refreshLocalMetadata(doc localDocument, item entry, libraryPath string) (bool, error) {
	path := filepath.Join(libraryPath, filepath.FromSlash(doc.File.Path))
	stat, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	fields := make(map[string]json.RawMessage, len(doc.Info)+1)
	for key, value := range doc.Info {
		fields[key] = value
	}
	changed := setStringField(fields, "title", item.Title)
	authorName := ""
	if len(item.Authors) > 0 {
		authorName = item.Authors[0].Name
	}
	changed = setStringField(fields, "author", authorName) || changed
	if published, ok := parsePublished(item.Published); ok {
		changed = setStringField(fields, "year", published.Format("2006")) || changed
	}
	if doc.File.Size != stat.Size() {
		file := doc.File
		file.Size = stat.Size()
		encoded, _ := json.Marshal(file)
		fields["file"] = encoded
		changed = true
	}
	if !changed {
		return false, nil
	}
	// Plato returns its non-serialized `reader` field as `readerInfo` in search
	// results. Move it back to `reader` for addDocument so local progress survives.
	if len(doc.ReaderInfo) > 0 && string(doc.ReaderInfo) != "null" {
		fields["reader"] = doc.ReaderInfo
	}
	delete(fields, "readerInfo")
	if err := emit(event{Type: "addDocument", Info: fields}); err != nil {
		return false, err
	}
	return true, nil
}

func readFeedPages(ctx context.Context, clients *serverHTTPClients, instance server, name string) ([]entry, error) {
	base, err := url.Parse(instance.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL: %w", err)
	}
	var all []entry
	href := instance.URL
	for page := 1; ; page++ {
		if ctx.Err() != nil {
			return all, context.Canceled
		}
		trace(fmt.Sprintf("fetching '%s' page %d: %s", name, page, href))
		if page == 1 {
			notify(fmt.Sprintf("Fetching '%s' catalog...", name))
		}
		current, err := fetchFeed(ctx, clients, base, href, instance)
		if err != nil {
			return nil, fmt.Errorf("fetch page %d: %w", page, err)
		}
		trace(fmt.Sprintf("page %d parsed %d entries", page, len(current.Entries)))
		all = append(all, current.Entries...)
		next := ""
		for _, l := range current.Links {
			if l.Rel == "next" {
				next = l.Href
				break
			}
		}
		if next == "" {
			break
		}
		href = next
	}
	return all, nil
}

func downloadOne(ctx context.Context, clients *serverHTTPClients, base *url.URL, instance server, item download, libraryPath string) error {
	if item.Link.Href == "" {
		return fmt.Errorf("no href for '%s'", item.Entry.Title)
	}
	target, err := resolve(base, item.Link.Href)
	if err != nil {
		return err
	}
	resp, err := request(ctx, clients, target, instance)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := os.MkdirAll(filepath.Dir(item.Path), 0755); err != nil {
		return err
	}
	f, err := os.Create(item.Path)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	stat, statErr := f.Stat()
	closeErr := f.Close()
	if copyErr != nil || statErr != nil || closeErr != nil {
		_ = os.Remove(item.Path)
		if copyErr != nil {
			return copyErr
		}
		if statErr != nil {
			return statErr
		}
		return closeErr
	}
	rel, err := filepath.Rel(libraryPath, item.Path)
	if err != nil || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return nil
	}
	now := time.Now()
	authorName := "Unknown Author"
	if len(item.Entry.Authors) > 0 && item.Entry.Authors[0].Name != "" {
		authorName = item.Entry.Authors[0].Name
	}
	year := ""
	if published, ok := parsePublished(item.Entry.Published); ok {
		year = published.Format("2006")
	}
	finished := strings.Contains(instance.URL, "/readbooks")
	stamp := now.Format("2006-01-02 15:04:05")
	info := documentInfo{
		Title: item.Entry.Title, Author: authorName, Year: year, Identifier: item.Entry.ID,
		Added:  stamp,
		File:   fileInfo{Path: filepath.ToSlash(rel), Kind: item.Ext, Size: stat.Size()},
		Reader: readerState{Opened: stamp, CurrentPage: 0, PagesCount: 1, Finished: finished, Dithered: false},
	}
	return emit(event{Type: "addDocument", Info: info})
}

func syncServer(ctx context.Context, clients *serverHTTPClients, cfg settings, libraryPath, savePath, name string, instance server, lines <-chan inputLine) error {
	// Use the optional configured display name for the folder, falling back to
	// the [servers] table key for compatibility with the original settings.
	folderName := instance.Name
	if folderName == "" {
		folderName = name
	}
	instancePath := filepath.Join(savePath, safeDirectoryName(folderName))
	if cfg.UseServerNameDirectories {
		if err := os.MkdirAll(instancePath, 0755); err != nil {
			return err
		}
	}
	searchPath := savePath
	if cfg.UseServerNameDirectories {
		searchPath = instancePath
	}
	localDocuments, searchErr := searchLibrary(ctx, searchPath, lines)
	if searchErr != nil {
		if errors.Is(searchErr, context.Canceled) {
			return searchErr
		}
		trace(fmt.Sprintf("could not read local Plato metadata for '%s': %v", name, searchErr))
	} else {
		trace(fmt.Sprintf("local Plato search returned %d documents for '%s'", len(localDocuments), name))
	}
	entries, err := readFeedPages(ctx, clients, instance, name)
	if err != nil {
		return err
	}
	trace(fmt.Sprintf("total entries collected: %d", len(entries)))
	results, err := buildDownloads(cfg, savePath, instancePath, entries)
	if err != nil {
		return err
	}
	indexed := localDocumentsByID(localDocuments)
	newDownloads := make([]download, 0, len(results))
	metadataUpdates := 0
	for _, item := range results {
		matched := false
		for _, doc := range indexed[documentKey(item.Entry.ID, item.Ext)] {
			if _, err := os.Stat(filepath.Join(libraryPath, filepath.FromSlash(doc.File.Path))); err != nil {
				continue
			}
			matched = true
			updated, err := refreshLocalMetadata(doc, item.Entry, libraryPath)
			if err != nil {
				return fmt.Errorf("refresh metadata for '%s': %w", item.Entry.Title, err)
			}
			if updated {
				metadataUpdates++
			}
		}
		if !matched {
			newDownloads = append(newDownloads, item)
		}
	}
	results = newDownloads
	trace(fmt.Sprintf("refreshed metadata for %d existing documents; %d new documents to download", metadataUpdates, len(results)))
	if len(results) > 0 {
		notify(fmt.Sprintf("Downloading %d books from '%s'", len(results), name))
	}
	total := len(results)
	failed := 0
	base, _ := url.Parse(instance.URL)
	for index, item := range results {
		if ctx.Err() != nil {
			break
		}
		if _, err := os.Stat(item.Path); err == nil {
			reportProgress(index+1, total)
			continue
		}
		if err := downloadOne(ctx, clients, base, instance, item, libraryPath); err != nil {
			trace(fmt.Sprintf("download error '%s': %v", item.Entry.Title, err))
			failed++
			_ = os.Remove(item.Path)
		}
		reportProgress(index+1, total)
	}
	trace("sync loop complete")
	if total > 0 {
		if failed == 0 {
			notify(fmt.Sprintf("Finished syncing with '%s'", name))
		} else {
			notify(fmt.Sprintf("Finished syncing with '%s'; %d download(s) failed", name, failed))
		}
	} else {
		notify(fmt.Sprintf("No new documents found on '%s'", name))
	}
	return nil
}

func runHook(ctx context.Context, lines <-chan inputLine) error {
	args := os.Args
	trace(fmt.Sprintf("args: %q", args))
	if len(args) < 5 {
		return fmt.Errorf("expected library path, save path, wifi, and online arguments; got %d", len(args)-1)
	}
	libraryPath, savePath := args[1], args[2]
	wifi, err := strconv.ParseBool(args[3])
	if err != nil {
		return fmt.Errorf("invalid wifi status %q: %w", args[3], err)
	}
	online, err := strconv.ParseBool(args[4])
	if err != nil {
		return fmt.Errorf("invalid online status %q: %w", args[4], err)
	}
	unlock, acquired, err := acquireLock()
	if err != nil {
		return fmt.Errorf("acquire sync lock: %w", err)
	}
	if !acquired {
		trace("lock already held, exiting")
		notify("OPDS sync is already running.")
		return nil
	}
	defer unlock()
	trace("lock acquired")
	cfg, err := loadSettings()
	if err != nil {
		return err
	}
	if len(cfg.Servers) == 0 {
		trace("no OPDS servers configured")
		notify("No OPDS servers configured.")
		return nil
	}
	if !online {
		if err := waitForNetwork(ctx, wifi, lines); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := os.MkdirAll(savePath, 0755); err != nil {
		return fmt.Errorf("create save directory %s: %w", savePath, err)
	}
	for name, instance := range cfg.Servers {
		if ctx.Err() != nil {
			trace("signal received; stopping sync")
			break
		}
		clients, err := newHTTPClients(cfg.configDir, instance)
		if err != nil {
			return fmt.Errorf("configure TLS for server %q: %w", name, err)
		}
		if err := syncServer(ctx, clients, cfg, libraryPath, savePath, name, instance, lines); err != nil {
			if errors.Is(err, context.Canceled) {
				break
			}
			return fmt.Errorf("server %q: %w", name, err)
		}
	}
	return nil
}

func main() {
	defer func() {
		if recovered := recover(); recovered != nil {
			message := fmt.Sprintf("PANIC: %v\n%s", recovered, debug.Stack())
			recordError(message)
			notify(fmt.Sprintf("OPDS panic: %v", recovered))
		}
	}()
	notify("OPDS sync started.")
	trace("=== plato-opds-go started ===")
	sigterm := make(chan os.Signal, 1)
	signal.Notify(sigterm, syscall.SIGTERM, os.Interrupt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-sigterm
		trace("termination signal received")
		cancel()
	}()
	if err := runHook(ctx, readStdinLines()); err != nil {
		message := err.Error()
		trace("ERROR: " + message)
		notify("Error: " + message)
		recordError(message)
		fmt.Fprintln(os.Stderr, "Error:", message)
		return
	}
	trace("=== plato-opds-go finished ===")
}
