// Package ipgeo says where an address is and which network it belongs to,
// from ip2region's offline databases. Lookups are local: the panel never
// sends an address anywhere to have it located.
package ipgeo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
)

const (
	// DefaultSource is where the databases are published. They change a few
	// times a month; a refresh that finds them unchanged costs one request
	// answered 304.
	DefaultSource = "https://raw.githubusercontent.com/lionsoul2014/ip2region/master/data/"

	// maxDownload is well above the IPv6 database's ~40 MB and stops a
	// misbehaving server from filling the disk.
	maxDownload     = 256 << 20
	downloadTimeout = 10 * time.Minute

	// cacheSize bounds the remembered lookups. The panel looks up the few
	// addresses online at a time, so the cache is cleared rather than aged.
	cacheSize = 4096
)

// Location is what the databases know about an address. Either field is
// empty when they do not say.
type Location struct {
	Region string `json:"region,omitempty"`
	ISP    string `json:"isp,omitempty"`
}

type database struct {
	file    string
	version *xdb.Version
}

var databases = [...]database{
	{file: "ip2region_v4.xdb", version: xdb.IPv4},
	{file: "ip2region_v6.xdb", version: xdb.IPv6},
}

// searcher is the part of xdb.Searcher the locator uses.
type searcher interface {
	Search(ip any) (string, error)
	Close()
}

// Locator answers lookups from the databases in its directory and keeps them
// current. Until a database has been fetched, addresses of its family are
// simply not located.
type Locator struct {
	dir    string
	source string
	client *http.Client
	open   func(path string, v *xdb.Version) (searcher, error)

	mu        sync.Mutex
	searchers [len(databases)]searcher
	cache     map[netip.Addr]Location
}

func New(dir string) *Locator {
	return &Locator{
		dir:    dir,
		source: DefaultSource,
		client: &http.Client{Timeout: downloadTimeout},
		open:   openDatabase,
		cache:  map[netip.Addr]Location{},
	}
}

// Load opens the databases already on disk. A missing one is not an error:
// the first Refresh fetches it.
func (l *Locator) Load() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reopen()
}

// reopen runs under the lock.
func (l *Locator) reopen() error {
	var errs []error
	for i, db := range databases {
		if l.searchers[i] != nil {
			l.searchers[i].Close()
			l.searchers[i] = nil
		}
		path := filepath.Join(l.dir, db.file)
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		s, err := l.open(path, db.version)
		if err != nil {
			errs = append(errs, fmt.Errorf("open %s: %w", db.file, err))
			continue
		}
		l.searchers[i] = s
	}
	clear(l.cache)
	return errors.Join(errs...)
}

// Close releases the open databases.
func (l *Locator) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, s := range l.searchers {
		if s != nil {
			s.Close()
			l.searchers[i] = nil
		}
	}
}

// Lookup locates an address. An address no database covers yet comes back
// as an empty Location.
func (l *Locator) Lookup(addr netip.Addr) Location {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return Location{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if loc, ok := l.cache[addr]; ok {
		return loc
	}
	family := 0
	if addr.Is6() {
		family = 1
	}
	s := l.searchers[family]
	if s == nil {
		return Location{}
	}
	raw, err := s.Search(addr.AsSlice())
	if err != nil {
		return Location{}
	}
	loc := describe(raw)
	if len(l.cache) >= cacheSize {
		clear(l.cache)
	}
	l.cache[addr] = loc
	return loc
}

// Refresh downloads every database that changed since it was last fetched
// and switches lookups to the new files. A database that fails to download
// or does not open keeps the copy already in use.
func (l *Locator) Refresh(ctx context.Context) error {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", l.dir, err)
	}
	type fetched struct {
		db   database
		part string
		etag string
	}
	var (
		ready []fetched
		errs  []error
	)
	for _, db := range databases {
		part, etag, err := l.fetch(ctx, db)
		if err != nil {
			errs = append(errs, fmt.Errorf("fetch %s: %w", db.file, err))
			continue
		}
		if part != "" {
			ready = append(ready, fetched{db: db, part: part, etag: etag})
		}
	}
	if len(ready) == 0 {
		return errors.Join(errs...)
	}

	// The open files are closed before they are replaced, which Windows
	// requires and which costs Linux nothing.
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.searchers {
		if l.searchers[i] != nil {
			l.searchers[i].Close()
			l.searchers[i] = nil
		}
	}
	for _, f := range ready {
		path := filepath.Join(l.dir, f.db.file)
		if err := os.Rename(f.part, path); err != nil {
			errs = append(errs, fmt.Errorf("install %s: %w", f.db.file, err))
			if rmErr := os.Remove(f.part); rmErr != nil {
				errs = append(errs, rmErr)
			}
			continue
		}
		if err := writeETag(path, f.etag); err != nil {
			errs = append(errs, err)
		}
	}
	if err := l.reopen(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// fetch downloads db when it changed upstream and checks that it opens. It
// returns the downloaded file's path, or "" when the copy on disk is current.
func (l *Locator) fetch(ctx context.Context, db database) (part, etag string, err error) {
	path := filepath.Join(l.dir, db.file)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.source+db.file, nil)
	if err != nil {
		return "", "", err
	}
	if tag := storedETag(path); tag != "" {
		req.Header.Set("If-None-Match", tag)
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return "", "", nil
	case http.StatusOK:
	default:
		return "", "", fmt.Errorf("server answered %s", resp.Status)
	}

	f, err := os.CreateTemp(l.dir, db.file+".*.part")
	if err != nil {
		return "", "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(f.Name())
		}
	}()
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxDownload+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", "", fmt.Errorf("download: %w", err)
	}
	if n > maxDownload {
		return "", "", fmt.Errorf("download exceeds %d bytes", maxDownload)
	}
	s, err := l.open(f.Name(), db.version)
	if err != nil {
		return "", "", fmt.Errorf("downloaded file does not open: %w", err)
	}
	s.Close()
	keep = true
	return f.Name(), resp.Header.Get("ETag"), nil
}

// storedETag is the tag of the copy on disk, which is only worth sending
// while that copy exists.
func storedETag(path string) string {
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	tag, err := os.ReadFile(path + ".etag")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(tag))
}

func writeETag(path, tag string) error {
	if tag == "" {
		if err := os.Remove(path + ".etag"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(path+".etag", []byte(tag+"\n"), 0o600)
}

// openDatabase opens a database for lookups, refusing a file that is not a
// database of the expected family.
func openDatabase(path string, want *xdb.Version) (searcher, error) {
	header, err := xdb.LoadHeaderFromFile(path)
	if err != nil {
		return nil, err
	}
	got, err := xdb.VersionFromHeader(header)
	if err != nil {
		return nil, err
	}
	if got.Id != want.Id {
		return nil, fmt.Errorf("holds %s addresses, want %s", got.Name, want.Name)
	}
	if err := xdb.VerifyFromFile(path); err != nil {
		return nil, err
	}
	index, err := xdb.LoadVectorIndexFromFile(path)
	if err != nil {
		return nil, err
	}
	return xdb.NewWithVectorIndex(want, path, index)
}

// describe turns "Country|Province|City|ISP|ISO" into a Location, "0"
// marking a field the database does not know. A Chinese address names its
// province and city without the country, the way people write it; a foreign
// one its country and city, which is as much as anyone reading it needs.
func describe(raw string) Location {
	fields := strings.Split(raw, "|")
	field := func(i int) string {
		if i >= len(fields) || fields[i] == "0" {
			return ""
		}
		return strings.TrimSpace(fields[i])
	}
	country, province, city, isp := field(0), field(1), field(2), field(3)
	if country == "Reserved" {
		return Location{Region: "内网或保留地址"}
	}
	domestic := country == "中国"
	var parts []string
	if !domestic && country != "" {
		parts = append(parts, country)
	}
	places := []string{province, city}
	if !domestic && city != "" {
		places = []string{city}
	}
	for _, p := range places {
		if p != "" && !slices.Contains(parts, p) {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 && country != "" {
		parts = append(parts, country)
	}
	sep := " "
	if domestic {
		sep = ""
	}
	return Location{Region: strings.Join(parts, sep), ISP: isp}
}
