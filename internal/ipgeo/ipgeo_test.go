package ipgeo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
)

func TestDescribe(t *testing.T) {
	cases := []struct {
		raw  string
		want Location
	}{
		{"中国|四川省|成都市|电信|CN", Location{Region: "四川省成都市", ISP: "电信"}},
		{"中国|北京市|北京市|移动|CN", Location{Region: "北京市", ISP: "移动"}},
		{"中国|四川省|0|电信|CN", Location{Region: "四川省", ISP: "电信"}},
		{"中国|0|0|0|CN", Location{Region: "中国"}},
		{"United States|California|Mountain View|Google LLC|US", Location{Region: "United States Mountain View", ISP: "Google LLC"}},
		{"Australia|Queensland|Brisbane|0|AU", Location{Region: "Australia Brisbane"}},
		{"Singapore|Singapore|Singapore|0|SG", Location{Region: "Singapore"}},
		{"Japan|Tokyo|0|0|JP", Location{Region: "Japan Tokyo"}},
		{"Reserved|Reserved|Reserved|0|0", Location{Region: "内网或保留地址"}},
		{"", Location{}},
	}
	for _, c := range cases {
		if got := describe(c.raw); got != c.want {
			t.Errorf("describe(%q) = %+v, want %+v", c.raw, got, c.want)
		}
	}
}

// fakeDB stands in for an xdb file: its content is the answer to every
// lookup, and "bad" does not open.
type fakeDB struct {
	answer string
	closed *atomic.Int32
}

func (f fakeDB) Search(any) (string, error) { return f.answer, nil }
func (f fakeDB) Close()                     { f.closed.Add(1) }

func fakeLocator(t *testing.T, source string) (*Locator, *atomic.Int32) {
	t.Helper()
	closed := &atomic.Int32{}
	l := New(t.TempDir())
	l.source = source
	l.open = func(path string, _ *xdb.Version) (searcher, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if string(b) == "bad" {
			return nil, errors.New("not a database")
		}
		return fakeDB{answer: string(b), closed: closed}, nil
	}
	return l, closed
}

type upstream struct {
	srv      *httptest.Server
	body     atomic.Value
	requests atomic.Int32
	ifNone   atomic.Value
}

func newUpstream(t *testing.T, body string) *upstream {
	u := &upstream{}
	u.body.Store(body)
	u.ifNone.Store("")
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.requests.Add(1)
		body := u.body.Load().(string)
		tag := `"` + body + `"`
		if strings.HasSuffix(r.URL.Path, "_v6.xdb") {
			body = strings.Replace(body, "CN", "US", 1)
			tag = `"v6-` + body + `"`
		}
		u.ifNone.Store(r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", tag)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func TestRefreshFetchesThenOnlyAsksWhetherItChanged(t *testing.T) {
	up := newUpstream(t, "中国|四川省|成都市|电信|CN")
	l, _ := fakeLocator(t, up.srv.URL+"/")

	if got := l.Lookup(netip.MustParseAddr("125.69.1.69")); got != (Location{}) {
		t.Fatalf("before any fetch got %+v, want nothing", got)
	}
	if err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := l.Lookup(netip.MustParseAddr("125.69.1.69")); got.Region != "四川省成都市" || got.ISP != "电信" {
		t.Fatalf("v4 lookup = %+v", got)
	}
	if got := l.Lookup(netip.MustParseAddr("::ffff:125.69.1.69")); got.Region != "四川省成都市" {
		t.Fatalf("a mapped address must be looked up as IPv4, got %+v", got)
	}
	if got := l.Lookup(netip.MustParseAddr("240e:398::1")); got.Region != "四川省成都市" {
		t.Fatalf("v6 lookup = %+v", got)
	}

	if err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if up.ifNone.Load().(string) == "" {
		t.Fatal("second refresh did not send the stored ETag")
	}
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Fatalf("left %s behind", e.Name())
		}
	}

	up.body.Store("中国|广东省|广州市|移动|CN")
	if err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := l.Lookup(netip.MustParseAddr("125.69.1.69")); got.Region != "广东省广州市" {
		t.Fatalf("after an upstream change got %+v; the cache must not outlive the database", got)
	}
}

func TestRefreshKeepsTheWorkingCopyWhenTheDownloadIsBad(t *testing.T) {
	up := newUpstream(t, "中国|四川省|成都市|电信|CN")
	l, _ := fakeLocator(t, up.srv.URL+"/")
	if err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	up.body.Store("bad")
	if err := l.Refresh(context.Background()); err == nil {
		t.Fatal("a download that does not open must be reported")
	}
	if got := l.Lookup(netip.MustParseAddr("125.69.1.69")); got.Region != "四川省成都市" {
		t.Fatalf("lost the working database: %+v", got)
	}
	b, err := os.ReadFile(filepath.Join(l.dir, "ip2region_v4.xdb"))
	if err != nil || string(b) != "中国|四川省|成都市|电信|CN" {
		t.Fatalf("database on disk = %q, %v", b, err)
	}
}

func TestLoadOpensWhatIsOnDisk(t *testing.T) {
	l, _ := fakeLocator(t, "http://127.0.0.1:1/")
	if err := l.Load(); err != nil {
		t.Fatalf("an empty directory is not an error: %v", err)
	}
	if err := os.WriteFile(filepath.Join(l.dir, "ip2region_v4.xdb"), []byte("中国|四川省|成都市|电信|CN"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.dir, "ip2region_v6.xdb"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Load(); err == nil {
		t.Fatal("a database that does not open must be reported")
	}
	if got := l.Lookup(netip.MustParseAddr("125.69.1.69")); got.Region != "四川省成都市" {
		t.Fatalf("the good database must still serve: %+v", got)
	}
	if got := l.Lookup(netip.MustParseAddr("240e:398::1")); got != (Location{}) {
		t.Fatalf("v6 = %+v, want nothing", got)
	}
}

// TestRealDatabases runs against downloaded databases when
// FLUXLITE_IP2REGION_DIR names their directory.
func TestRealDatabases(t *testing.T) {
	dir := os.Getenv("FLUXLITE_IP2REGION_DIR")
	if dir == "" {
		t.Skip("FLUXLITE_IP2REGION_DIR not set")
	}
	l := New(dir)
	if err := l.Load(); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for addr, want := range map[string]string{
		"125.69.1.69":    "四川省成都市",
		"8.8.8.8":        "United States",
		"192.168.1.1":    "内网或保留地址",
		"240e:398::1":    "四川省",
		"::ffff:8.8.8.8": "United States",
	} {
		if got := l.Lookup(netip.MustParseAddr(addr)); !strings.HasPrefix(got.Region, want) {
			t.Errorf("%s = %+v, want region starting %q", addr, got, want)
		}
	}
}
