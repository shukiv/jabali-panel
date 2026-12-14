package userops

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

var (
	ErrResellerIsAdmin          = errors.New("userops: an admin account cannot be a reseller")
	ErrResellerIsCustomer       = errors.New("userops: a reseller customer cannot become a reseller")
	ErrResellerNoUsername       = errors.New("userops: reseller account has no username")
	ErrNotReseller              = errors.New("userops: account is not a reseller")
	ErrResellerHasCustomers     = errors.New("userops: reseller has customers")
	ErrResellerPackageUnlimited = errors.New("userops: reseller package has an unlimited quota")
	ErrPackageNotAllowed        = repository.ErrPackageNotAllowed
	ErrCustomerNeedsPackage     = repository.ErrCustomerNeedsPackage
	ErrResellerQuotaExceeded    = errors.New("userops: reseller quota exceeded")
)

func MakeReseller(ctx context.Context, d Deps, user *models.User) error {
	if user == nil || d.Resellers == nil {
		return ErrDeps
	}
	if user.IsAdmin {
		return ErrResellerIsAdmin
	}
	if user.ParentUserID != nil {
		return ErrResellerIsCustomer
	}
	if user.Username == nil || *user.Username == "" {
		return ErrResellerNoUsername
	}
	if user.IsReseller {
		q, err := d.Resellers.GetQuota(ctx, user.ID)
		if err != nil {
			return err
		}
		q.ResellerID = user.ID
		return d.Resellers.SetQuota(ctx, q)
	}
	if err := d.Resellers.SetIsReseller(ctx, user.ID, true); err != nil {
		return fmt.Errorf("make %s a reseller: %w", usernameOf(user), err)
	}
	return d.Resellers.SetQuota(ctx, models.ResellerQuota{ResellerID: user.ID})
}

func UnmakeReseller(ctx context.Context, d Deps, user *models.User) error {
	if user == nil || d.Resellers == nil {
		return ErrDeps
	}
	if !user.IsReseller || user.IsAdmin {
		return ErrNotReseller
	}
	n, err := d.Resellers.CountCustomers(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("count customers of %s: %w", usernameOf(user), err)
	}
	if n > 0 {
		return fmt.Errorf("%w: %s", ErrResellerHasCustomers, usernameOf(user))
	}
	if err := d.Resellers.SetIsReseller(ctx, user.ID, false); err != nil {
		return fmt.Errorf("unmake %s a reseller: %w", usernameOf(user), err)
	}
	return nil
}

func SetResellerQuota(ctx context.Context, d Deps, reseller *models.User, q models.ResellerQuota) error {
	if reseller == nil || d.Resellers == nil {
		return ErrDeps
	}
	if !reseller.IsReseller || reseller.IsAdmin {
		return ErrNotReseller
	}
	q.ResellerID = reseller.ID
	return d.Resellers.SetQuota(ctx, q)
}

func SetResellerPackages(ctx context.Context, d Deps, reseller *models.User, packageIDs []string) error {
	if reseller == nil || d.Resellers == nil || d.Packages == nil {
		return ErrDeps
	}
	if !reseller.IsReseller || reseller.IsAdmin {
		return ErrNotReseller
	}
	for _, id := range packageIDs {
		p, err := d.Packages.FindByID(ctx, id)
		if err != nil {
			return fmt.Errorf("load package %q for reseller %s: %w", id, usernameOf(reseller), err)
		}
		if p.DiskQuotaMB == 0 || p.BandwidthQuotaMB == 0 {
			return fmt.Errorf("%w: %s", ErrResellerPackageUnlimited, p.Name)
		}
	}
	return d.Resellers.SetAllowedPackages(ctx, reseller.ID, packageIDs)
}

func AttachCustomer(ctx context.Context, d Deps, reseller, customer *models.User) error {
	if reseller == nil || customer == nil || d.Resellers == nil {
		return ErrDeps
	}
	err := d.Resellers.AttachCustomer(ctx, reseller.ID, customer.ID)
	switch {
	case errors.Is(err, repository.ErrCustomerNeedsPackage):
		return fmt.Errorf("%w: %s has no hosting package; give it one of %s's packages (jabali reseller show %s) and attach again", ErrCustomerNeedsPackage, usernameOf(customer), usernameOf(reseller), usernameOf(reseller))
	case errors.Is(err, repository.ErrQuotaAccounts), errors.Is(err, repository.ErrQuotaDisk), errors.Is(err, repository.ErrQuotaBandwidth):
		return fmt.Errorf("%w: attach %s to %s: %v", ErrResellerQuotaExceeded, usernameOf(customer), usernameOf(reseller), err)
	case errors.Is(err, repository.ErrPackageUnlimited):
		return fmt.Errorf("%w: attach %s to %s: %v", ErrResellerPackageUnlimited, usernameOf(customer), usernameOf(reseller), err)
	case err != nil:
		return fmt.Errorf("attach %s to %s: %w", usernameOf(customer), usernameOf(reseller), err)
	default:
		return nil
	}
}

func DetachCustomer(ctx context.Context, d Deps, customer *models.User) error {
	if customer == nil || d.Resellers == nil {
		return ErrDeps
	}
	if customer.ParentUserID == nil {
		return nil
	}
	if err := d.Resellers.SetParent(ctx, customer.ID, nil); err != nil {
		return fmt.Errorf("detach %s from reseller: %w", usernameOf(customer), err)
	}
	return nil
}

func usernameOf(u *models.User) string {
	if u != nil && u.Username != nil && *u.Username != "" {
		return *u.Username
	}
	return "account without username"
}
