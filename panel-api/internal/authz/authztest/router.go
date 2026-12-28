package authztest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/app"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/reconciler"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// recordingAgent answers every command with {} and records it.
type recordingAgent struct{ w *World }

func (a recordingAgent) Call(_ context.Context, cmd string, params any) (json.RawMessage, error) {
	a.w.record(Call{Kind: "agent", Name: cmd, Args: argsJSON([]any{params})})
	if cmd == "php.version.list" && a.w.PHPVersions != nil {
		response, err := json.Marshal(map[string][]string{"versions": a.w.PHPVersions})
		if err != nil {
			return nil, fmt.Errorf("encode PHP versions: %w", err)
		}
		return response, nil
	}
	return json.RawMessage(`{}`), nil
}

var (
	redisOnce  sync.Once
	redisSrv   *miniredis.Miniredis
	redisErr   error
	kratosOnce sync.Once
	kratosSrv  *httptest.Server
)

// NewRouter builds the panel's router on a fresh World: the generated
// fakes for every repository dependency, a recording agent, a database
// that answers no query (sqlmock without expectations) and an empty Redis.
func NewRouter() (*gin.Engine, *World, error) {
	return NewRouterWithOptions(WorldOptions{})
}

// WorldOptions enables fixture behavior that only specific tests need. The
// zero value preserves the default fake-world answers used by other harnesses.
type WorldOptions struct {
	VerifiedDomains  bool
	BWebPushEndpoint string
	PHPVersions      []string
}

// NewRouterWithOptions builds the panel's router with explicit fake-world
// behavior enabled for the caller.
func NewRouterWithOptions(options WorldOptions) (*gin.Engine, *World, error) {
	gin.SetMode(gin.TestMode)
	kratosOnce.Do(func() {
		kratosSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/sessions/whoami") {
				http.NotFound(w, r)
				return
			}
			cookie, err := r.Cookie("ory_kratos_session")
			if err != nil {
				http.Error(w, `{"error":"missing session"}`, http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"active":true,"authenticated_at":%q,"identity":{"id":%q,"traits":{"email":"%s@example.test"}}}`, time.Now().UTC().Format(time.RFC3339Nano), cookie.Value, cookie.Value)
		}))
	})
	w := &World{
		VerifiedDomains:  options.VerifiedDomains,
		BWebPushEndpoint: options.BWebPushEndpoint,
		PHPVersions:      options.PHPVersions,
	}
	deps, err := buildDeps(w)
	if err != nil {
		return nil, nil, err
	}
	cfg := config.Defaults()
	cfg.Auth.Kratos.PublicURL = kratosSrv.URL
	cfg.Auth.Kratos.AdminURL = kratosSrv.URL
	flagPath := filepath.Join(os.TempDir(), "jabali-authztest-docker-tenant-enabled")
	if err := os.WriteFile(flagPath, nil, 0o644); err != nil {
		return nil, nil, err
	}
	deps.DockerTenantFlagPath = flagPath
	oldRoutePrinter := gin.DebugPrintRouteFunc
	gin.DebugPrintRouteFunc = func(string, string, string, int) {}
	router := app.NewWithDeps(cfg, deps)
	gin.DebugPrintRouteFunc = oldRoutePrinter
	return router, w, nil
}

func buildDeps(w *World) (app.Deps, error) {
	redisOnce.Do(func() { redisSrv, redisErr = miniredis.Run() })
	if redisErr != nil {
		return app.Deps{}, redisErr
	}
	redisSrv.FlushAll()
	raw, _, err := sqlmock.New()
	if err != nil {
		return app.Deps{}, err
	}
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: true}), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return app.Deps{}, err
	}

	var deps app.Deps
	v := reflect.ValueOf(&deps).Elem()
	fakes := fakesFor(w)
	agentType := reflect.TypeFor[agent.AgentInterface]()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		ft := f.Type()
		switch {
		case ft == agentType:
			f.Set(reflect.ValueOf(recordingAgent{w}))
		case ft.Kind() == reflect.Interface:
			if fake, ok := fakes[ft]; ok {
				f.Set(reflect.ValueOf(fake))
			}
		case ft == reflect.TypeFor[*gorm.DB]():
			f.Set(reflect.ValueOf(db))
		case ft == reflect.TypeFor[*redis.Client]():
			f.Set(reflect.ValueOf(redis.NewClient(&redis.Options{Addr: redisSrv.Addr()})))
		case ft == reflect.TypeFor[*slog.Logger]():
			f.Set(reflect.ValueOf(slog.New(slog.NewTextHandler(io.Discard, nil))))
		case ft.Kind() == reflect.Pointer:
			// Zero values, as the OpenAPI coverage test uses: registration
			// only captures them; a request that uses one may fail, and
			// the harness then counts that route as not proven.
			if v.Type().Field(i).Name != "KratosClient" {
				f.Set(reflect.New(ft.Elem()))
			}
		}
	}
	deps.QuotaMount = "/home"
	// A zero Queue has no Redis client and panics on Publish (the account
	// delete publishes when it disables a backup schedule): use the harness
	// Redis, as production builds it.
	deps.NotificationQueue = notifications.NewQueue(deps.Redis)
	deps.Resellers = resellerHarnessRepo{World: w}
	deps.ResellerReads = resellerHarnessReads{World: w}
	deps.ResellerPackages = resellerPackageHarnessStore{}
	// A real reconciler, never started: Schedule only marks a key dirty (a
	// zero one panics in a handler's goroutine, outside gin's recovery).
	deps.Reconciler = reconciler.New(deps.Domains, deps.Users, recordingAgent{w}, deps.Log, reconciler.Config{})
	wireReconciler(deps.Reconciler, fakes, recordingAgent{w}, deps.Log)
	return deps, nil
}

// The reseller routes are mounted against these fixture repositories so the
// authorization sweep reaches their ownership checks without SQL state.
type resellerHarnessRepo struct {
	repository.ResellerRepository
	World *World
}

func (r resellerHarnessRepo) IsCustomerOf(_ context.Context, resellerID, userID string) (bool, error) {
	return (resellerID == Reseller1 && userID == Customer1) || (resellerID == Reseller2 && userID == Customer2), nil
}
func (resellerHarnessRepo) GetQuota(context.Context, string) (models.ResellerQuota, error) {
	return models.ResellerQuota{MaxAccounts: 10, MaxDiskMB: 1000, MaxBandwidthMB: 1000}, nil
}
func (resellerHarnessRepo) AllowedPackages(context.Context, string) ([]string, error) {
	return []string{}, nil
}
func (resellerHarnessRepo) SetCustomerPackage(context.Context, string, *string) error { return nil }
func (resellerHarnessRepo) SetCustomerSuspendedByReseller(context.Context, string, bool) error {
	return nil
}
func (resellerHarnessRepo) CreateCustomer(context.Context, string, *models.User) error { return nil }

// Account deletes call this for every non-admin target. The World has no
// reseller packages, so there is nothing to delete.
func (resellerHarnessRepo) DeleteOwnedPackages(context.Context, string) error { return nil }

// resellerPackageHarnessStore answers every ResellerPackageStore method from
// the two fixture packages: ResellerPackage1 is Reseller1's, ResellerPackage2
// is Reseller2's. Any other (reseller, id) pair is ErrNotFound, as the real
// store answers for another reseller's package and for a missing id alike.
// It embeds nothing: an unanswered method would panic into a 500.
type resellerPackageHarnessStore struct{}

func (resellerPackageHarnessStore) owned(resellerID, id string) (*repository.OwnedPackage, bool) {
	if (resellerID != Reseller1 || id != ResellerPackage1) && (resellerID != Reseller2 || id != ResellerPackage2) {
		return nil, false
	}
	base := "01JM0000000000000000000001"
	return &repository.OwnedPackage{
		Package:  models.HostingPackage{ID: id, Name: "own package", OwnerResellerID: &resellerID, BasePackageID: &base, DiskQuotaMB: 100, BandwidthQuotaMB: 100},
		BaseName: "base package",
	}, true
}

func (s resellerPackageHarnessStore) ListOwned(_ context.Context, resellerID string) ([]repository.OwnedPackage, error) {
	for _, id := range []string{ResellerPackage1, ResellerPackage2} {
		if p, ok := s.owned(resellerID, id); ok {
			return []repository.OwnedPackage{*p}, nil
		}
	}
	return []repository.OwnedPackage{}, nil
}

func (s resellerPackageHarnessStore) GetOwned(_ context.Context, resellerID, id string) (*repository.OwnedPackage, error) {
	if p, ok := s.owned(resellerID, id); ok {
		return p, nil
	}
	return nil, repository.ErrNotFound
}

func (s resellerPackageHarnessStore) UpdateOwned(_ context.Context, resellerID, id string, _ repository.ResellerEditFunc, _ []string) (*models.HostingPackage, []string, error) {
	if p, ok := s.owned(resellerID, id); ok {
		return &p.Package, nil, nil
	}
	return nil, nil, repository.ErrNotFound
}

func (s resellerPackageHarnessStore) DeleteOwned(_ context.Context, resellerID, id string) (*models.HostingPackage, error) {
	if p, ok := s.owned(resellerID, id); ok {
		return &p.Package, nil
	}
	return nil, repository.ErrNotFound
}

// No fixture reseller has an allowed base package.
func (resellerPackageHarnessStore) CreateResellerPackage(context.Context, string, string, func(*models.HostingPackage, string) (*models.HostingPackage, error)) (*models.HostingPackage, error) {
	return nil, repository.ErrBaseNotAllowed
}

type resellerHarnessReads struct {
	repository.ResellerReadRepository
	World *World
}

func (resellerHarnessReads) Allocated(context.Context, string) (models.ResellerAllocation, error) {
	return models.ResellerAllocation{}, nil
}
func (resellerHarnessReads) ListCustomers(context.Context, string) ([]models.ResellerCustomer, error) {
	return []models.ResellerCustomer{}, nil
}
func (resellerHarnessReads) ListCustomersPage(context.Context, string, string, int, int) ([]models.User, int64, error) {
	return []models.User{}, 0, nil
}

// wireReconciler calls each With* method of the reconciler whose arguments
// are all fakes, the agent or the logger, the way serve.go wires the real
// one. A handler that schedules work in a goroutine then reaches fakes, not
// a nil repository (a panic there is outside gin's recovery and ends the
// test binary).
func wireReconciler(rec *reconciler.Reconciler, fakes map[reflect.Type]any, ag agent.AgentInterface, log *slog.Logger) {
	rv := reflect.ValueOf(rec)
	for i := 0; i < rv.NumMethod(); i++ {
		m := rv.Type().Method(i)
		if !strings.HasPrefix(m.Name, "With") {
			continue
		}
		mt := rv.Method(i).Type()
		args := make([]reflect.Value, 0, mt.NumIn())
		for j := 0; j < mt.NumIn(); j++ {
			pt := mt.In(j)
			switch {
			case pt == reflect.TypeFor[agent.AgentInterface]():
				args = append(args, reflect.ValueOf(ag))
			case pt == reflect.TypeFor[*slog.Logger]():
				args = append(args, reflect.ValueOf(log))
			default:
				if f, ok := fakes[pt]; ok {
					args = append(args, reflect.ValueOf(f))
				}
			}
		}
		if len(args) == mt.NumIn() && !mt.IsVariadic() {
			rv.Method(i).Call(args)
		}
	}
}
