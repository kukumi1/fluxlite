// Package store persists nodes, routes, operator accounts and audit records
// in a single SQLite file.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflicts with an existing record")
)

// Store owns the database handle and exposes typed accessors.
type Store struct {
	db *sql.DB
}

// Open prepares the database at path, creating and migrating it as needed.
func Open(ctx context.Context, path string) (*Store, error) {
	// busy_timeout keeps concurrent writers from failing outright; foreign_keys
	// is off by default in SQLite and must be enabled per connection.
	// synchronous NORMAL is SQLite's recommendation under WAL: a commit no
	// longer waits for the disk, and a power cut can lose the last commits
	// but never corrupts the database. With FULL every one of the panel's
	// small periodic writes was a flush of its own.
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// SQLite tolerates one writer; a larger pool only produces lock contention.
	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}

	// SQLite creates the file with the process umask, which commonly yields
	// 0644. The rows hold encrypted node credentials and session tokens, so
	// the file is restricted to its owner regardless of umask. WAL and shared
	// memory sidecars carry the same data and need the same treatment.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !os.IsNotExist(err) {
			db.Close()
			return nil, fmt.Errorf("restrict database permissions: %w", err)
		}
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// DB exposes the handle for callers that need a transaction.
func (s *Store) DB() *sql.DB { return s.db }

// migrations are applied in order; each runs exactly once. Never edit a
// migration that has shipped, append a new one instead.
var migrations = []string{
	`CREATE TABLE IF NOT EXISTS nodes (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		name          TEXT    NOT NULL UNIQUE,
		host          TEXT    NOT NULL,
		ssh_port      INTEGER NOT NULL,
		ssh_user      TEXT    NOT NULL,
		auth_type     TEXT    NOT NULL,
		auth_secret   BLOB    NOT NULL,
		via_node_id   INTEGER REFERENCES nodes(id) ON DELETE RESTRICT,
		port_start    INTEGER NOT NULL,
		port_end      INTEGER NOT NULL,
		host_key      TEXT    NOT NULL DEFAULT '',
		arch          TEXT    NOT NULL DEFAULT '',
		os_id         TEXT    NOT NULL DEFAULT '',
		init_system   TEXT    NOT NULL DEFAULT '',
		udp_capable   INTEGER,
		realm_version TEXT    NOT NULL DEFAULT '',
		status        TEXT    NOT NULL DEFAULT 'unknown',
		last_seen     DATETIME,
		created_at    DATETIME NOT NULL,
		updated_at    DATETIME NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS routes (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		name       TEXT    NOT NULL UNIQUE,
		target     TEXT    NOT NULL,
		protocol   TEXT    NOT NULL,
		enabled    INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS route_hops (
		route_id   INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
		hop_order  INTEGER NOT NULL,
		node_id    INTEGER NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
		relay_port INTEGER NOT NULL,
		PRIMARY KEY (route_id, hop_order)
	)`,

	// One listener per port per node. This is what stops two routes from
	// silently claiming the same port on the same machine.
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_route_hops_node_port
		ON route_hops(node_id, relay_port)`,

	`CREATE INDEX IF NOT EXISTS idx_route_hops_node ON route_hops(node_id)`,

	`CREATE TABLE IF NOT EXISTS users (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		username      TEXT    NOT NULL UNIQUE,
		password_hash TEXT    NOT NULL,
		totp_secret   TEXT    NOT NULL DEFAULT '',
		totp_enrolled INTEGER NOT NULL DEFAULT 0,
		failed_count  INTEGER NOT NULL DEFAULT 0,
		locked_until  DATETIME,
		created_at    DATETIME NOT NULL,
		updated_at    DATETIME NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS sessions (
		token      TEXT PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		expires_at DATETIME NOT NULL,
		created_at DATETIME NOT NULL
	)`,

	`CREATE INDEX IF NOT EXISTS idx_sessions_expiry ON sessions(expires_at)`,

	`CREATE TABLE IF NOT EXISTS audit_logs (
		id     INTEGER PRIMARY KEY AUTOINCREMENT,
		ts     DATETIME NOT NULL,
		actor  TEXT NOT NULL,
		action TEXT NOT NULL,
		target TEXT NOT NULL DEFAULT '',
		detail TEXT NOT NULL DEFAULT '',
		ip     TEXT NOT NULL DEFAULT ''
	)`,

	`CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_logs(ts DESC)`,

	// Enrollment tokens let an operator paste one command onto a new machine
	// instead of typing its address and credentials into the panel. The node's
	// private key is generated here and never leaves the panel; the script
	// only ever receives the public half.
	`CREATE TABLE IF NOT EXISTS enroll_tokens (
		token          TEXT PRIMARY KEY,
		name           TEXT    NOT NULL,
		host           TEXT    NOT NULL,
		ssh_port       INTEGER NOT NULL,
		ssh_user       TEXT    NOT NULL,
		port_start     INTEGER NOT NULL,
		port_end       INTEGER NOT NULL,
		via_node_id    INTEGER REFERENCES nodes(id) ON DELETE SET NULL,
		private_key    BLOB    NOT NULL,
		authorized_key TEXT    NOT NULL,
		expires_at     DATETIME NOT NULL,
		used_at        DATETIME,
		node_id        INTEGER REFERENCES nodes(id) ON DELETE SET NULL,
		created_at     DATETIME NOT NULL
	)`,

	`CREATE INDEX IF NOT EXISTS idx_enroll_expiry ON enroll_tokens(expires_at)`,

	`ALTER TABLE nodes ADD COLUMN skip_udp_probe INTEGER NOT NULL DEFAULT 0`,

	// Display names became free-form (Chinese, punctuation), so the identifier
	// that reaches systemd and the filesystem is split out. Existing routes
	// keep their current name as slug: their deployed unit names must not
	// change underneath them.
	`ALTER TABLE routes ADD COLUMN slug TEXT NOT NULL DEFAULT ''`,
	`UPDATE routes SET slug = name WHERE slug = ''`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_routes_slug ON routes(slug)`,

	`ALTER TABLE enroll_tokens ADD COLUMN skip_udp_probe INTEGER NOT NULL DEFAULT 0`,

	// Verification measures each hop's reach to what it forwards to. Keeping
	// the result lets the route list show the shape of the chain's latency
	// without re-running a probe on every page load.
	`ALTER TABLE route_hops ADD COLUMN latency_ms INTEGER`,
	`ALTER TABLE route_hops ADD COLUMN latency_at DATETIME`,

	// Liveness is sampled in the background alongside latency. Reading it from
	// here keeps the status endpoint a database query; asking the nodes on
	// every page load meant an SSH session per hop, which is why the route
	// list could not poll it.
	`ALTER TABLE route_hops ADD COLUMN running INTEGER`,
	`ALTER TABLE route_hops ADD COLUMN checked_at DATETIME`,

	// Byte counters live in the kernel and reset on reboot or a firewall
	// flush, so the panel keeps its own running total. raw_in/raw_out hold the
	// last reading the delta was computed against; NULL means no baseline has
	// been taken yet, which is not the same as a counter sitting at zero.
	`CREATE TABLE IF NOT EXISTS route_traffic (
		route_id   INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
		hop_order  INTEGER NOT NULL,
		bytes_in   INTEGER NOT NULL DEFAULT 0,
		bytes_out  INTEGER NOT NULL DEFAULT 0,
		raw_in     INTEGER,
		raw_out    INTEGER,
		updated_at DATETIME,
		PRIMARY KEY (route_id, hop_order)
	)`,

	// Daily buckets are the entry hop's traffic only: every byte the route
	// carries enters there, and summing all hops would count each byte once
	// per machine it passed through.
	`CREATE TABLE IF NOT EXISTS route_traffic_daily (
		route_id  INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
		day       TEXT    NOT NULL,
		bytes_in  INTEGER NOT NULL DEFAULT 0,
		bytes_out INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (route_id, day)
	)`,

	// A per-period byte cap. NULL means uncapped; the period is derived from
	// the reset day rather than stored, so there is no window state that can
	// drift out of step with the calendar.
	`ALTER TABLE routes ADD COLUMN quota_bytes INTEGER`,
	`ALTER TABLE routes ADD COLUMN quota_reset_day INTEGER NOT NULL DEFAULT 1`,
	`ALTER TABLE routes ADD COLUMN quota_paused_at DATETIME`,

	// One row per node: the latest snapshot, overwritten in place. Every
	// measured column is nullable because a busybox without the file, or a
	// container that hides the counter, has to be storable as "not known"
	// rather than as a zero that reads like an idle machine.
	`CREATE TABLE IF NOT EXISTS node_metrics (
		node_id      INTEGER PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
		cpu_percent  REAL,
		cores        INTEGER,
		cpu_model    TEXT NOT NULL DEFAULT '',
		mem_total    INTEGER,
		mem_used     INTEGER,
		swap_total   INTEGER,
		swap_used    INTEGER,
		disk_total   INTEGER,
		disk_used    INTEGER,
		load1        REAL,
		load5        REAL,
		load15       REAL,
		uptime_sec   INTEGER,
		kernel       TEXT NOT NULL DEFAULT '',
		net_rx_bytes INTEGER,
		net_tx_bytes INTEGER,
		net_rx_rate  INTEGER,
		net_tx_rate  INTEGER,
		mem_source   TEXT NOT NULL DEFAULT 'host',
		container    TEXT NOT NULL DEFAULT '',
		collected_at DATETIME NOT NULL
	)`,

	// Opening a root shell is a bigger step than reading a dashboard, so it is
	// gated on re-proving the password behind an already-valid session. The
	// mark lives on the session row and therefore expires with it — there is
	// no separate lifetime to reason about, and revoking sessions disarms the
	// console at the same time.
	`ALTER TABLE sessions ADD COLUMN console_unlocked_at DATETIME`,

	// Deliberately not part of userColumns: that query runs on every
	// authenticated request, and an avatar is read once for the profile page.
	`ALTER TABLE users ADD COLUMN avatar BLOB`,

	`CREATE TABLE IF NOT EXISTS console_commands (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		name       TEXT NOT NULL,
		command    TEXT NOT NULL,
		created_at DATETIME NOT NULL
	)`,

	// Repair: the avatar column above was inserted into the middle of this
	// list rather than appended. Progress is tracked as a count, so on a
	// database that had already applied everything the loop started past that
	// index and skipped it — new databases got the column, existing ones
	// silently did not. The shipped entry stays where it is because editing a
	// migration that has shipped is what caused this; this appended copy is
	// what existing databases run. alreadyApplied skips it wherever the column
	// is already present, so both paths converge.
	`ALTER TABLE users ADD COLUMN avatar BLOB`,

	// A ticket that names a target node replaces that node's credentials
	// instead of creating a second one, which is what a reinstalled machine
	// needs: same node id, so every route still points at it. No foreign key,
	// because a token outlives nothing — it expires in an hour, and completion
	// re-reads the node anyway.
	`ALTER TABLE enroll_tokens ADD COLUMN target_node_id INTEGER`,

	// Whether a hop here may bind [::]. Nullable because "not probed yet" and
	// "no IPv6" lead to different decisions.
	`ALTER TABLE nodes ADD COLUMN ipv6_capable INTEGER`,
	`ALTER TABLE nodes ADD COLUMN listen_ipv6 INTEGER NOT NULL DEFAULT 0`,

	// The IPv6 entry switch belongs to the route, not the node. On a node it
	// widened every relay at once, and the first one whose port was already
	// held on a specific IPv6 address by another program collided and stopped —
	// taking down a route that had nothing to do with the request.
	`ALTER TABLE routes ADD COLUMN listen_ipv6 INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE nodes DROP COLUMN listen_ipv6`,

	// The address a v6 entry actually answers on. Host is the panel's dial
	// target and stays IPv4, so without this the panel can only print the IPv4
	// address and a working v6 entry looks like nothing happened.
	`ALTER TABLE nodes ADD COLUMN ipv6_address TEXT NOT NULL DEFAULT ''`,

	// A public IPv6 address the provider forwards to the node's IPv4, typed in
	// by the operator. The probe cannot find it: the machine never holds it.
	`ALTER TABLE nodes ADD COLUMN ipv6_entry TEXT NOT NULL DEFAULT ''`,

	// IPv4 and IPv6 routes are listed, counted and allocated apart, so a name
	// only has to be unique within its family. The inline UNIQUE on name can
	// only go by rebuilding the table. It is one statement so it cannot be
	// resumed halfway: a restart that picked up after the pragma would drop
	// routes with foreign keys on, and the cascade would take every hop and
	// traffic row with it. The pragma is a no-op inside a transaction, hence
	// outside the BEGIN.
	`PRAGMA foreign_keys = OFF;
	BEGIN;
	CREATE TABLE routes_rebuilt (
		id              INTEGER PRIMARY KEY AUTOINCREMENT,
		name            TEXT    NOT NULL,
		target          TEXT    NOT NULL,
		protocol        TEXT    NOT NULL,
		enabled         INTEGER NOT NULL DEFAULT 1,
		created_at      DATETIME NOT NULL,
		updated_at      DATETIME NOT NULL,
		slug            TEXT    NOT NULL DEFAULT '',
		quota_bytes     INTEGER,
		quota_reset_day INTEGER NOT NULL DEFAULT 1,
		quota_paused_at DATETIME,
		listen_ipv6     INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO routes_rebuilt (id, name, target, protocol, enabled, created_at, updated_at,
		slug, quota_bytes, quota_reset_day, quota_paused_at, listen_ipv6)
	SELECT id, name, target, protocol, enabled, created_at, updated_at,
		slug, quota_bytes, quota_reset_day, quota_paused_at, listen_ipv6
	FROM routes;
	DROP TABLE routes;
	ALTER TABLE routes_rebuilt RENAME TO routes;
	CREATE UNIQUE INDEX idx_routes_slug ON routes(slug);
	CREATE UNIQUE INDEX idx_routes_family_name ON routes(listen_ipv6, name);
	COMMIT;
	PRAGMA foreign_keys = ON;`,

	`CREATE TABLE IF NOT EXISTS singbox_users (
		id                 INTEGER PRIMARY KEY AUTOINCREMENT,
		node_id            INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
		name               TEXT    NOT NULL,
		protocol           TEXT    NOT NULL,
		port               INTEGER NOT NULL,
		enabled            INTEGER NOT NULL DEFAULT 1,
		source             TEXT    NOT NULL DEFAULT 'managed',
		status             TEXT    NOT NULL DEFAULT 'unknown',
		service_name       TEXT    NOT NULL DEFAULT '',
		config_path        TEXT    NOT NULL DEFAULT '',
		external_path      TEXT    NOT NULL DEFAULT '',
		config_blob        BLOB,
		base_quota_bytes   INTEGER NOT NULL,
		top_up_bytes       INTEGER NOT NULL DEFAULT 0,
		used_in            INTEGER NOT NULL DEFAULT 0,
		used_out           INTEGER NOT NULL DEFAULT 0,
		raw_in             INTEGER NOT NULL DEFAULT 0,
		raw_out            INTEGER NOT NULL DEFAULT 0,
		period_started_at  DATETIME NOT NULL,
		period_ends_at     DATETIME NOT NULL,
		period_days        INTEGER NOT NULL DEFAULT 30,
		quota_paused_at    DATETIME,
		created_at         DATETIME NOT NULL,
		updated_at         DATETIME NOT NULL,
		UNIQUE(node_id, name),
		UNIQUE(node_id, port)
	)`,

	`ALTER TABLE singbox_users ADD COLUMN expires_at DATETIME`,
	`ALTER TABLE singbox_users ADD COLUMN period_days INTEGER NOT NULL DEFAULT 30`,
	`UPDATE singbox_users SET expires_at = datetime(created_at, '+365 days') WHERE expires_at IS NULL`,

	`CREATE TABLE IF NOT EXISTS user_recovery (
		user_id     INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		question    TEXT NOT NULL,
		answer_hash TEXT NOT NULL,
		code_hash   BLOB NOT NULL CHECK(length(code_hash) = 32)
	)`,
	`CREATE TABLE IF NOT EXISTS telegram_integration (id INTEGER PRIMARY KEY CHECK(id=1), config BLOB NOT NULL)`,
}

func init() {
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS subscriptions (id INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL,enabled INTEGER NOT NULL,status TEXT NOT NULL,quota_bytes INTEGER NOT NULL CHECK(quota_bytes>=0),used_bytes INTEGER NOT NULL DEFAULT 0,expires_at DATETIME,created_at DATETIME NOT NULL,token_hash BLOB NOT NULL UNIQUE CHECK(length(token_hash)=32))`,
		`CREATE TABLE IF NOT EXISTS subscription_members (subscription_id INTEGER NOT NULL REFERENCES subscriptions(id) ON DELETE RESTRICT,user_id INTEGER PRIMARY KEY REFERENCES singbox_users(id) ON DELETE RESTRICT,node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,protocol TEXT NOT NULL,last_in INTEGER NOT NULL DEFAULT 0,last_out INTEGER NOT NULL DEFAULT 0)`,
		`ALTER TABLE subscriptions ADD COLUMN token_secret BLOB`,
		`ALTER TABLE subscriptions ADD COLUMN mode TEXT NOT NULL DEFAULT 'owned'; UPDATE subscriptions SET mode='collection' WHERE enabled=1 AND status='active' AND quota_bytes=0 AND expires_at IS NULL`,
		`ALTER TABLE nodes ADD COLUMN sort_order INTEGER`,
		`ALTER TABLE routes ADD COLUMN sort_order INTEGER`,
		`ALTER TABLE singbox_users ADD COLUMN upload_limit_bps INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE singbox_users ADD COLUMN download_limit_bps INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE singbox_users ADD COLUMN rate_limit_error TEXT NOT NULL DEFAULT ''`)

	// Slots 55-62 held the withdrawn connection audit. Production applied them
	// before they were removed, so its schema_version already counts them.
	// Without these placeholders the next real migration would sit at an index
	// that database has already passed, and would never run there.
	for range 8 {
		migrations = append(migrations, retiredMigration)
	}

	// A relay can be running and still go nowhere: its next hop or landing has
	// stopped answering. The sampler already dials that address to time it;
	// keeping the verdict lets a dead link be told apart from one that simply
	// has not been measured lately.
	migrations = append(migrations,
		`ALTER TABLE route_hops ADD COLUMN reachable INTEGER`,
		`ALTER TABLE route_hops ADD COLUMN reach_at DATETIME`)

	// Panel-wide preferences: alert choices, latency test points. Values are
	// JSON owned by the service; the store only keeps them.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`)

	// Each machine's latency to the test points, every few minutes, kept for a
	// week. Times are unix seconds so history can be bucketed in SQL.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS latency_samples (
			node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			target  TEXT NOT NULL,
			at      INTEGER NOT NULL,
			avg_ms  INTEGER,
			loss    INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_latency_samples_node_at ON latency_samples(node_id, at)`,
		`CREATE TABLE IF NOT EXISTS return_routes (
			node_id    INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			target     TEXT NOT NULL,
			route      TEXT NOT NULL DEFAULT '',
			hops       TEXT NOT NULL DEFAULT '[]',
			error      TEXT NOT NULL DEFAULT '',
			checked_at INTEGER NOT NULL,
			PRIMARY KEY (node_id, target)
		)`,
		`ALTER TABLE subscriptions ADD COLUMN info_nodes INTEGER NOT NULL DEFAULT 0`)

	// Return routes are now traced over TCP and judged from announced
	// prefixes, against test points of their own. The first table held
	// verdicts by the old rules under the latency points' names; they are
	// rebuilt on the next round, so it is replaced rather than migrated.
	migrations = append(migrations,
		`DROP TABLE IF EXISTS return_routes`,
		`CREATE TABLE IF NOT EXISTS return_routes (
			node_id    INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			target     TEXT NOT NULL,
			line       TEXT NOT NULL DEFAULT '',
			confidence TEXT NOT NULL DEFAULT '',
			verdict    TEXT NOT NULL DEFAULT '{}',
			hops       TEXT NOT NULL DEFAULT '[]',
			error      TEXT NOT NULL DEFAULT '',
			checked_at INTEGER NOT NULL,
			PRIMARY KEY (node_id, target)
		)`)

	// Latency is measured over IPv6 as well as IPv4 for machines that have
	// it. Every sample taken so far was IPv4.
	migrations = append(migrations,
		`ALTER TABLE latency_samples ADD COLUMN family INTEGER NOT NULL DEFAULT 4`)

	// Return-route hops now carry where they are and who runs them. Traces
	// taken before have none and would not be redone for a day; marking them
	// as never checked has the next round retrace every machine.
	migrations = append(migrations,
		`UPDATE return_routes SET checked_at = 0`)

	// The latest block check per machine and address family, kept so the
	// page shows it between runs and a change can be told from a repeat.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS block_checks (
			node_id    INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			family     INTEGER NOT NULL,
			kind       TEXT NOT NULL,
			label      TEXT NOT NULL,
			note       TEXT NOT NULL DEFAULT '',
			targets    TEXT NOT NULL DEFAULT '[]',
			checked_at INTEGER NOT NULL,
			PRIMARY KEY (node_id, family)
		)`)

	// Speed tests run on demand: a job covers some machines and test points;
	// each machine's run records where it left from and the traffic it used,
	// and each point and mode its speeds.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS speed_jobs (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at  INTEGER NOT NULL,
			finished_at INTEGER NOT NULL DEFAULT 0,
			status      TEXT NOT NULL,
			params      TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS speed_runs (
			job_id        INTEGER NOT NULL REFERENCES speed_jobs(id) ON DELETE CASCADE,
			node_id       INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			egress        TEXT NOT NULL DEFAULT '',
			traffic_bytes INTEGER NOT NULL DEFAULT 0,
			error         TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (job_id, node_id)
		)`,
		`CREATE TABLE IF NOT EXISTS speed_results (
			job_id  INTEGER NOT NULL REFERENCES speed_jobs(id) ON DELETE CASCADE,
			node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			point   TEXT NOT NULL,
			mode    TEXT NOT NULL,
			rtt     TEXT NOT NULL DEFAULT '',
			down    REAL,
			up      REAL,
			retrans REAL,
			retried INTEGER NOT NULL DEFAULT 0,
			error   TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (job_id, node_id, point, mode)
		)`)

	// A machine's run splits its traffic into download and upload and keeps
	// when it started and ended, for the result's footer.
	migrations = append(migrations,
		`ALTER TABLE speed_runs ADD COLUMN rx_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE speed_runs ADD COLUMN tx_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE speed_runs ADD COLUMN started_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE speed_runs ADD COLUMN finished_at INTEGER NOT NULL DEFAULT 0`)

	// A test can also check the route back to each point: the line, TCP
	// latency and loss, large-packet latency and loss, and the UDP line.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS quality_results (
			job_id  INTEGER NOT NULL REFERENCES speed_jobs(id) ON DELETE CASCADE,
			node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			point   TEXT NOT NULL,
			item    TEXT NOT NULL,
			line    TEXT NOT NULL DEFAULT '',
			ms      INTEGER,
			loss    INTEGER,
			error   TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (job_id, node_id, point, item)
		)`)

	// A test can run over IPv4 and IPv6 together, so every result says which
	// it was; those recorded so far were the job's one family.
	migrations = append(migrations,
		`CREATE TABLE speed_results_v2 (
			job_id  INTEGER NOT NULL REFERENCES speed_jobs(id) ON DELETE CASCADE,
			node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			point   TEXT NOT NULL,
			mode    TEXT NOT NULL,
			rtt     TEXT NOT NULL DEFAULT '',
			down    REAL,
			up      REAL,
			retrans REAL,
			retried INTEGER NOT NULL DEFAULT 0,
			error   TEXT NOT NULL DEFAULT '',
			family  INTEGER NOT NULL,
			PRIMARY KEY (job_id, node_id, point, mode, family)
		)`,
		`INSERT INTO speed_results_v2
			SELECT r.job_id, r.node_id, r.point, r.mode, r.rtt, r.down, r.up, r.retrans, r.retried, r.error,
				COALESCE(json_extract(j.params, '$.family'), 4)
			FROM speed_results r JOIN speed_jobs j ON j.id = r.job_id`,
		`DROP TABLE speed_results`,
		`ALTER TABLE speed_results_v2 RENAME TO speed_results`,
		`CREATE TABLE quality_results_v2 (
			job_id  INTEGER NOT NULL REFERENCES speed_jobs(id) ON DELETE CASCADE,
			node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
			point   TEXT NOT NULL,
			item    TEXT NOT NULL,
			line    TEXT NOT NULL DEFAULT '',
			ms      INTEGER,
			loss    INTEGER,
			error   TEXT NOT NULL DEFAULT '',
			family  INTEGER NOT NULL,
			PRIMARY KEY (job_id, node_id, point, item, family)
		)`,
		`INSERT INTO quality_results_v2
			SELECT q.job_id, q.node_id, q.point, q.item, q.line, q.ms, q.loss, q.error,
				COALESCE(json_extract(j.params, '$.family'), 4)
			FROM quality_results q JOIN speed_jobs j ON j.id = q.job_id`,
		`DROP TABLE quality_results`,
		`ALTER TABLE quality_results_v2 RENAME TO quality_results`,
		`CREATE INDEX IF NOT EXISTS idx_speed_results_job ON speed_results(job_id)`,
		`CREATE INDEX IF NOT EXISTS idx_quality_results_job ON quality_results(job_id)`)

	// The probe: machines report to the panel through Komari's agent, which
	// needs no SSH access. Uuids and tokens are the agents' own, so agents
	// moved over from Komari keep working; display holds the fields only the
	// public page shows. Samples are kept as sums so minutes, five minutes
	// and hours can each be added to as they arrive.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS probe_clients (
			uuid       TEXT PRIMARY KEY,
			token      TEXT NOT NULL UNIQUE,
			name       TEXT NOT NULL,
			info       TEXT NOT NULL DEFAULT '{}',
			display    TEXT NOT NULL DEFAULT '{}',
			hidden     INTEGER NOT NULL DEFAULT 0,
			weight     INTEGER NOT NULL DEFAULT 0,
			node_id    INTEGER REFERENCES nodes(id) ON DELETE SET NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS probe_metrics (
			client     TEXT NOT NULL,
			res        INTEGER NOT NULL,
			bucket     INTEGER NOT NULL,
			n          INTEGER NOT NULL,
			cpu        REAL NOT NULL,
			ram        REAL NOT NULL,
			swap       REAL NOT NULL,
			load1      REAL NOT NULL,
			load5      REAL NOT NULL,
			load15     REAL NOT NULL,
			disk       REAL NOT NULL,
			net_in     REAL NOT NULL,
			net_out    REAL NOT NULL,
			process    REAL NOT NULL,
			tcp        REAL NOT NULL,
			udp        REAL NOT NULL,
			total_up   INTEGER NOT NULL,
			total_down INTEGER NOT NULL,
			PRIMARY KEY (client, res, bucket)
		) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS probe_ping_tasks (
			id       INTEGER PRIMARY KEY,
			name     TEXT NOT NULL,
			type     TEXT NOT NULL,
			target   TEXT NOT NULL,
			interval INTEGER NOT NULL,
			weight   INTEGER NOT NULL DEFAULT 0,
			clients  TEXT NOT NULL DEFAULT '[]'
		)`,
		`CREATE TABLE IF NOT EXISTS probe_ping (
			task   INTEGER NOT NULL,
			client TEXT NOT NULL,
			res    INTEGER NOT NULL,
			bucket INTEGER NOT NULL,
			sent   INTEGER NOT NULL,
			lost   INTEGER NOT NULL,
			sum    REAL NOT NULL,
			min    REAL,
			max    REAL,
			PRIMARY KEY (task, client, res, bucket)
		) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS probe_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`)

	// A probe machine is matched to the panel's machine by address; once the
	// operator picks one, or picks none, the matching leaves it alone.
	migrations = append(migrations,
		`ALTER TABLE probe_clients ADD COLUMN node_manual INTEGER NOT NULL DEFAULT 0`)

	// Probe, line-quality and speed-test responsibilities moved to the
	// standalone PULSE observatory. Historical slots above stay intact so
	// schema_version on existing databases lines up; this appended step drops
	// the retired tables and settings keys cleanly.
	migrations = append(migrations,
		`DROP TABLE IF EXISTS probe_metrics;
		DROP TABLE IF EXISTS probe_ping;
		DROP TABLE IF EXISTS probe_ping_tasks;
		DROP TABLE IF EXISTS probe_clients;
		DROP TABLE IF EXISTS probe_settings;
		DROP TABLE IF EXISTS quality_results;
		DROP TABLE IF EXISTS speed_results;
		DROP TABLE IF EXISTS speed_runs;
		DROP TABLE IF EXISTS speed_jobs;
		DROP TABLE IF EXISTS block_checks;
		DROP TABLE IF EXISTS return_routes;
		DROP TABLE IF EXISTS latency_samples;
		DELETE FROM settings WHERE key IN ('latency.targets', 'return.settings');`)

	// A node may run an agent that pushes its metrics every few seconds instead
	// of waiting for the next SSH sample. Its token is stored only as a hash.
	migrations = append(migrations,
		`CREATE TABLE IF NOT EXISTS node_agents (
			node_id        INTEGER PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
			token_hash     TEXT NOT NULL UNIQUE,
			installed_at   DATETIME NOT NULL,
			last_report_at DATETIME
		)`,
		`ALTER TABLE node_metrics ADD COLUMN source TEXT NOT NULL DEFAULT 'ssh'`)
}

// retiredMigration holds the place of a migration whose feature was withdrawn
// after it shipped. Progress is a count, so the slot must survive the feature.
const retiredMigration = `SELECT 1`

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_version: %w", err)
	}

	var current int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := s.db.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (0)`); err != nil {
			return fmt.Errorf("seed schema_version: %w", err)
		}
		current = 0
	case err != nil:
		return fmt.Errorf("read schema_version: %w", err)
	}

	// A database ahead of this binary has applied migrations it does not know.
	// Starting anyway would skip every migration appended later at an index
	// that database has passed, with nothing to say so.
	if current > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than the %d migrations this build knows; "+
			"a shipped migration was removed instead of being replaced with retiredMigration", current, len(migrations))
	}

	for i := current; i < len(migrations); i++ {
		// Mode conversion and version publication must commit together: a crash
		// cannot leave an added column with the data conversion silently skipped.
		if i == 48 {
			hasMode, err := s.hasColumn(ctx, "subscriptions", "mode")
			if err != nil {
				return err
			}
			err = s.inTx(ctx, func(tx *sql.Tx) error {
				if !hasMode {
					if _, err := tx.ExecContext(ctx, `ALTER TABLE subscriptions ADD COLUMN mode TEXT NOT NULL DEFAULT 'owned'`); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, `UPDATE subscriptions SET mode='collection' WHERE mode='owned' AND enabled=1 AND status='active' AND quota_bytes=0 AND expires_at IS NULL`); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `UPDATE schema_version SET version=49`)
				return err
			})
			if err != nil {
				return fmt.Errorf("apply migration 49: %w", err)
			}
			continue
		}
		done, err := s.alreadyApplied(ctx, migrations[i])
		if err != nil {
			return err
		}
		if !done {
			if _, err := s.db.ExecContext(ctx, migrations[i]); err != nil {
				return fmt.Errorf("apply migration %d: %w", i+1, err)
			}
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE schema_version SET version = ?`, i+1); err != nil {
			return fmt.Errorf("record migration %d: %w", i+1, err)
		}
	}
	// Keep this schema guard independent of schema_version. Older deployed
	// builds could have recorded the migration while the ALTER itself was
	// skipped, which would otherwise leave period queries unusable.
	hasPeriodDays, err := s.hasColumn(ctx, "singbox_users", "period_days")
	if err != nil {
		return fmt.Errorf("check sing-box period_days column: %w", err)
	}
	if !hasPeriodDays {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE singbox_users ADD COLUMN period_days INTEGER NOT NULL DEFAULT 30`); err != nil {
			return fmt.Errorf("add sing-box period_days column: %w", err)
		}
	}
	return nil
}

var addColumnPattern = regexp.MustCompile(`(?i)^\s*ALTER\s+TABLE\s+(\w+)\s+ADD\s+COLUMN\s+(\w+)`)
var dropColumnPattern = regexp.MustCompile(`(?i)^\s*ALTER\s+TABLE\s+(\w+)\s+DROP\s+COLUMN\s+(\w+)`)

// alreadyApplied reports whether a migration's effect is present regardless of
// what schema_version claims.
//
// Only adding or dropping a column can legitimately be a no-op. SQLite has no
// IF NOT EXISTS for either, so a database created from a CREATE TABLE that
// already lists the column would fail here on every start: its schema_version
// says the migration is pending while its schema says it is done. Every other
// statement must apply cleanly, so an unrecognised one is always executed.
func (s *Store) alreadyApplied(ctx context.Context, stmt string) (bool, error) {
	if m := addColumnPattern.FindStringSubmatch(stmt); m != nil {
		return s.hasColumn(ctx, m[1], m[2])
	}
	if m := dropColumnPattern.FindStringSubmatch(stmt); m != nil {
		has, err := s.hasColumn(ctx, m[1], m[2])
		return !has, err
	}
	return false, nil
}

func (s *Store) hasColumn(ctx context.Context, table, column string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return false, fmt.Errorf("inspect %s.%s: %w", table, column, err)
	}
	return n > 0, nil
}

// inTx runs fn inside a transaction, rolling back on error.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		// The rollback error is deliberately discarded: the caller needs the
		// original failure, not the cleanup outcome.
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}
