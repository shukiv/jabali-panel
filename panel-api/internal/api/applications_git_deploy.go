package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// An app can't be installed, or cloned, onto a domain that deploys from Git
// (ADR-0178): each deployment replaces the directory the site serves, so the
// app would drop out of the site at the next one.
const (
	gitDeployDomainCode   = "git_deploy_domain"
	gitDeployDomainDetail = "Apps can't be installed on a domain that deploys from Git: each deploy replaces the site's files. Install the app on another domain or subdomain, or turn Git deployment off for this domain first."
	// The Git settings are gone, but the site is still served from a release.
	gitReleaseDomainDetail = "Apps can't be installed on a domain that deploys from Git: each deploy replaces the site's files. Install the app on another domain or subdomain."
)

// gitDeployRefusal refuses an app on a domain that deploys from Git. Its
// message is for the user.
type gitDeployRefusal struct{ detail string }

func (e *gitDeployRefusal) Error() string { return e.detail }

// checkGitDeploy returns a *gitDeployRefusal when dom deploys from Git: its
// owner saved Git settings for it, or its site is served from a release that
// a deployment made live. Settings a previous owner saved don't count
// (ADR-0178). A nil repos skips the settings and checks the document root.
func checkGitDeploy(ctx context.Context, repos repository.DomainGitRepoRepository, dom *models.Domain) error {
	if repos != nil {
		row, err := repos.Get(ctx, dom.ID)
		if err == nil && row.UserID == dom.UserID {
			return &gitDeployRefusal{detail: gitDeployDomainDetail}
		}
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("load the Git settings: %w", err)
		}
	}
	if servedFromGitRelease(dom) {
		return &gitDeployRefusal{detail: gitReleaseDomainDetail}
	}
	return nil
}

// servedFromGitRelease reports whether dom's document root is a Git release,
// domains/<name>/current or a folder in it (gitdeploy.DocRoot).
func servedFromGitRelease(dom *models.Domain) bool {
	marker := "/domains/" + dom.Name + "/current"
	root := filepath.Clean(dom.DocRoot)
	i := strings.Index(root, marker)
	if i < 0 {
		return false
	}
	rest := root[i+len(marker):]
	return rest == "" || rest[0] == '/'
}
