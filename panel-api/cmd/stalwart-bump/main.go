// Command stalwart-bump finds a new signed Stalwart release and rewrites the
// pin (STALWART_VERSION in install.sh and install/stalwart.sha256).
//
//	stalwart-bump -download DIR   look for a newer same-major release; if there
//	                              is one, fetch its tarball, .sha256 and
//	                              .sigstore.json into DIR and write DIR/version
//	stalwart-bump -apply DIR      rewrite the pin from a downloaded release
//	                              (the workflow runs cosign verify-blob first)
//
// Both print a markdown report on stdout. It never copies release-note text.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"
)

func main() {
	installPath := flag.String("install", "install.sh", "path to install.sh")
	shaPath := flag.String("sha", "install/stalwart.sha256", "path to install/stalwart.sha256")
	dlDir := flag.String("download", "", "look for a newer release and download it into `dir`")
	applyDir := flag.String("apply", "", "rewrite the pin from the release downloaded into `dir`")
	signer := flag.String("signer", "", "regexp the signing certificate's SAN must match (with -apply)")
	flag.Parse()
	if (*dlDir == "") == (*applyDir == "") {
		fmt.Fprintln(os.Stderr, "stalwart-bump: give exactly one of -download or -apply")
		os.Exit(2)
	}
	if err := run(*installPath, *shaPath, *dlDir, *applyDir, *signer); err != nil {
		fmt.Fprintln(os.Stderr, "stalwart-bump:", err)
		os.Exit(1)
	}
}

func run(installPath, shaPath, dlDir, applyDir, signer string) error {
	if applyDir != "" {
		if signer == "" {
			return fmt.Errorf("-apply needs -signer")
		}
		v, err := os.ReadFile(applyDir + "/version")
		if err != nil {
			return err
		}
		report, err := applyBump(applyDir, strings.TrimSpace(string(v)), installPath, shaPath, signer, time.Now())
		if err != nil {
			return err
		}
		fmt.Print(report)
		return nil
	}

	src, err := os.ReadFile(installPath)
	if err != nil {
		return err
	}
	pin, err := readPin(src)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := newHTTPClient()
	rels, err := listReleases(ctx, c, os.Getenv("GITHUB_TOKEN"))
	if err != nil {
		return err
	}
	bump, major, err := pickRelease(pin, rels)
	if err != nil {
		return err
	}
	if major != nil {
		fmt.Printf("### New Stalwart major release\n\nStalwart %s exists (%s%s) and the pin is %s. "+
			"A major release can change the data store, so it needs a manual migration; nothing was changed.\n\n",
			major.Version, releaseBase, major.Version, pin)
	}
	if bump == nil {
		fmt.Printf("Stalwart pin %s: no newer signed release in the same major.\n", pin)
		return nil
	}
	if err := download(ctx, c, bump, dlDir); err != nil {
		return err
	}
	fmt.Printf("Stalwart %s → %s downloaded; signature check next.\n", pin, bump.Version)
	return nil
}
