package dcrpg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseUnit(t *testing.T) {
	tests := []struct {
		in   string
		mult float64
		base string
		fail bool
	}{
		{"1", 1.0, "", false},                        // no base unit
		{" ", 1.0, "", false},                        // white space
		{"8kB", 8.0, "kB", false},                    // basic
		{"8 kB ", 8.0, "kB", false},                  // spaces discarded
		{"kB", 1.0, "kB", false},                     // no numeric part
		{".8kB", 0.8, "kB", false},                   // decimal w/ no int
		{"122B", 122.0, "B", false},                  // different base unit
		{"-400MB", -400.0, "MB", false},              // negative
		{".kB", 0.0, "", true},                       // invalid numeric part
		{"1.1.1kB", 0.0, "", true},                   // invalid numeric part
		{"8kB63", 8.0, "kB63", false},                // number in base unit
		{"1.21 GW", 1.21, "GW", false},               // strip space between number and base unit
		{"J/s", 1.0, "J/s", false},                   // complex base unit
		{"kg m^2 / s^2", 1.0, "kg m^2 / s^2", false}, // complex base unit
		{"-v", -1.0, "v", false},                     // consider a lone dash prefix as a negation
		{"7 dog years", 7.0, "dog years", false},     // base unit with spaces
		{"", 1.0, "", false},                         // empty string
	}

	for i := range tests {
		ti := &tests[i]
		mult, base, err := parseUnit(ti.in)
		if err != nil && !ti.fail {
			t.Errorf("parseUnit(%s) failed: %v", ti.in, err)
		} else if err == nil && ti.fail {
			t.Errorf("parseUnit(%s) was supposed to fail.", ti.in)
		}
		if mult != ti.mult {
			t.Errorf("parseUnit(%s) returned mult %f, expected %f", ti.in, mult, ti.mult)
		}
		if base != ti.base {
			t.Errorf("parseUnit(%s) returned base %s, expected %s", ti.in, base, ti.base)
		}
		t.Logf("multiple=%f, base=%s", mult, base)
	}
}

type tzStubConnector struct {
	connsOpened atomic.Int32
	serverTZ    string
	startupTZ   string
}

func (c *tzStubConnector) Connect(context.Context) (driver.Conn, error) {
	c.connsOpened.Add(1)
	return &tzStubConn{serverTZ: c.serverTZ, tz: c.startupTZ}, nil
}
func (c *tzStubConnector) Driver() driver.Driver { return nil }

type tzStubConn struct {
	serverTZ string
	tz       string
}

func (c *tzStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unimplemented") }
func (c *tzStubConn) Close() error                        { return nil }
func (c *tzStubConn) Begin() (driver.Tx, error)           { return nil, errors.New("unimplemented") }
func (c *tzStubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.EqualFold(strings.TrimSpace(query), "SHOW TIME ZONE") {
		return &tzStubRows{val: c.tz}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}
func (c *tzStubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	q := strings.TrimSpace(query)
	if strings.EqualFold(q, "SET TIME ZONE DEFAULT") {
		c.tz = c.serverTZ
		return driver.RowsAffected(0), nil
	}
	if strings.HasPrefix(strings.ToUpper(q), "SET TIME ZONE ") {
		val := strings.TrimSpace(q[len("SET TIME ZONE "):])
		c.tz = strings.Trim(val, "'")
		return driver.RowsAffected(0), nil
	}
	return nil, errors.New("unexpected exec: " + query)
}

type tzStubRows struct {
	val  string
	done bool
}

func (r *tzStubRows) Columns() []string { return []string{"TimeZone"} }
func (r *tzStubRows) Close() error      { return nil }
func (r *tzStubRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

func TestCheckDefaultTimeZonePinsSingleConn(t *testing.T) {
	conn := &tzStubConnector{serverTZ: "America/New_York", startupTZ: "UTC"}
	db := sql.OpenDB(conn)
	defer db.Close()
	// Force unpinned *sql.DB calls to open fresh connections instead of reusing
	// an idle connection, reproducing pooled multi-connection behavior.
	db.SetMaxIdleConns(0)

	defTZ, curTZ, err := CheckDefaultTimeZone(db)
	if err != nil {
		t.Fatalf("CheckDefaultTimeZone failed: %v", err)
	}
	if curTZ != "UTC" {
		t.Errorf("currentTZ = %q, want UTC", curTZ)
	}
	if defTZ != "America/New_York" {
		t.Errorf("defaultTZ = %q, want America/New_York", defTZ)
	}
	if got := conn.connsOpened.Load(); got != 1 {
		t.Errorf("CheckDefaultTimeZone opened %d connections, want 1 pinned connection", got)
	}
}
