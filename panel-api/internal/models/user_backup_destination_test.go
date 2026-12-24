package models

import "testing"

// GH #2907: the package's tenant destination kinds.

func TestNormalizeTenantBackupKindsCSV(t *testing.T) {
	for in, want := range map[string]string{
		"":                "",
		" , ":             "",
		"sftp":            "sftp",
		"s3":              "s3",
		"S3, SFTP":        "sftp,s3",
		"s3,s3,sftp,sftp": "sftp,s3",
		" sftp ,, s3 ":    "sftp,s3",
	} {
		got, err := NormalizeTenantBackupKindsCSV(in)
		if err != nil || got != want {
			t.Errorf("NormalizeTenantBackupKindsCSV(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	// The admin kinds are not tenant kinds.
	for _, bad := range []string{"local", "b2", "azure", "gcs", "rest", "sftp,local", "ftp", "s3;sftp"} {
		if got, err := NormalizeTenantBackupKindsCSV(bad); err == nil {
			t.Errorf("NormalizeTenantBackupKindsCSV(%q) = %q, want an error", bad, got)
		}
	}
}

func TestAllowsTenantBackupKind(t *testing.T) {
	p := func(csv string) HostingPackage { return HostingPackage{TenantBackupDestinationKinds: csv} }
	tests := []struct {
		pkg  HostingPackage
		kind string
		want bool
	}{
		{p(""), "sftp", false}, // empty list = the feature is off
		{p(""), "s3", false},
		{p("sftp"), "sftp", true},
		{p("sftp"), "s3", false},
		{p("sftp,s3"), "s3", true},
		{p(" S3 "), "s3", true},
		{p("s3"), "S3", true},
		{p("s3"), "", false},
		{p("s3"), "local", false},
		// A stored value that is not a tenant kind never allows anything.
		{p("local,b2"), "local", false},
		{p("local,b2"), "b2", false},
		{p("local,s3"), "s3", true},
		// The admin backup kinds list does not feed the tenant one.
		{HostingPackage{AllowedBackupDestinationKinds: "sftp,s3"}, "sftp", false},
	}
	for _, tc := range tests {
		if got := tc.pkg.AllowsTenantBackupKind(tc.kind); got != tc.want {
			t.Errorf("package %q AllowsTenantBackupKind(%q) = %v, want %v", tc.pkg.TenantBackupDestinationKinds, tc.kind, got, tc.want)
		}
	}
}
