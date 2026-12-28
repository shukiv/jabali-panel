package dbconnlimit

import "testing"

func TestMariaDB(t *testing.T) {
	for _, c := range []struct {
		name       string
		hasPackage bool
		cap, pools uint64
		want       int
	}{
		{"package cap 20, pools 10+10", true, 20, 20, 50},
		{"package cap 80", true, 80, 20, 90},
		{"no package, pools 80+40", false, 0, 120, 130},
		{"no package, no pools", false, 0, 0, 50},
		{"the cap of a package the account is not on is not used", false, 80, 0, 50},
		{"pools above the package cap win", true, 20, 200, 210},
		{"clamped", true, 1 << 40, 0, MaxLimit},
	} {
		if got := MariaDB(c.hasPackage, c.cap, c.pools); got != c.want {
			t.Errorf("%s: MariaDB = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestPostgres(t *testing.T) {
	if n, ok := Postgres(25); !ok || n != 25 {
		t.Fatalf("Postgres(25) = %d, %v", n, ok)
	}
	if _, ok := Postgres(0); ok {
		t.Fatal("Postgres(0) must not be sent: CONNECTION LIMIT 0 locks a role out")
	}
}
