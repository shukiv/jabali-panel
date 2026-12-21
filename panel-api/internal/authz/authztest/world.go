// Package authztest runs the panel's real router against fakes in which
// every row belongs to tenant B, so a test can call each route as tenant A
// with B's ids and see whether B's data leaks or changes (ADR "central
// authorization"). It is imported by tests only.
package authztest

//go:generate go run ./gen

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Tenant and reseller fixture accounts. Every id of B's starts with BPrefix, and every string
// of a row B owns starts with Marker, so a leak is a substring search. The
// marker is plain lowercase letters, so it stays a valid user or host name.
const (
	UserA     = "01JAAAAAAAAAAAAAAAAAAAAAAA"
	UserB     = "01JBBBBBBBBBBBBBBBBBBBBBBB"
	Admin     = "01JCCCCCCCCCCCCCCCCCCCCCCC"
	BPrefix   = "01JB"
	Marker    = "bsecret"
	Reseller1 = "01JDDDDDDDDDDDDDDDDDDDDD"
	Customer1 = "01JEEEEEEEEEEEEEEEEEEEEEEE" // Customer1 belongs to Reseller1 in the harness fixtures.
	Reseller2 = "01JFFFFFFFFFFFFFFFFFFFFF"
	Customer2 = "01JGGGGGGGGGGGGGGGGGGGGGGG" // Customer2 belongs to Reseller2 in the harness fixtures.
	// ResellerPackage1 is a package Reseller1 owns, ResellerPackage2 one
	// Reseller2 owns (the reseller's own packages routes).
	ResellerPackage1 = "01JHHHHHHHHHHHHHHHHHHHHHHH"
	ResellerPackage2 = "01JKKKKKKKKKKKKKKKKKKKKKKK"

	// MissingPrefix starts an id that names no row: a lookup of it finds
	// nothing, as the real repository would for an id that does not exist.
	MissingPrefix = "01JZ"
	// TenantBWebPushEndpoint is the fake browser subscription owned by tenant B.
	TenantBWebPushEndpoint = "https://push.example.test/01JBBBBBBBBBBBBBBBBBBBBBBB"
)

// Token is the API token a test sends to act as userID (a full token: no
// scopes, so the token's scope check never hides the ownership check).
func Token(userID string) string { return "jat_" + userID }

// Call is one repository or agent call a request made.
type Call struct {
	Kind    string // "repo" or "agent"
	Name    string // "DomainRepository.FindByID", or the agent command
	Args    string // the arguments as JSON (the context left out)
	Mutator bool   // a repository call that is not a read
}

// TouchesB reports whether the call's arguments name B or B's data.
func (c Call) TouchesB() bool {
	return strings.Contains(c.Args, BPrefix) || strings.Contains(c.Args, Marker)
}

// World is the state behind one router: what each call returns and what it
// was asked.
type World struct {
	mu               sync.Mutex
	calls            []Call
	seq              int
	VerifiedDomains  bool
	BWebPushEndpoint string
	PHPVersions      []string
}

// Calls returns the calls so far.
func (w *World) Calls() []Call {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Call(nil), w.calls...)
}

func (w *World) record(c Call) {
	w.mu.Lock()
	w.calls = append(w.calls, c)
	w.mu.Unlock()
}

func (w *World) newID(owner string) string {
	w.mu.Lock()
	w.seq++
	n := w.seq
	w.mu.Unlock()
	prefix := "01JH" // nobody's
	switch owner {
	case UserA:
		prefix = "01JA"
	case UserB:
		prefix = BPrefix
	case Admin:
		prefix = "01JC"
	case Reseller1:
		prefix = "01JD"
	case Customer1:
		prefix = "01JE"
	case Reseller2:
		prefix = "01JF"
	case Customer2:
		prefix = "01JG"
	}
	return fmt.Sprintf("%s%022d", prefix, n)
}

// domainOf is the domain an owner's domain-scoped rows hang off.
func domainOf(owner string) string {
	switch owner {
	case UserA:
		return "01JAAAAAAAAAAAAAAAAAAAAA0D"
	case Admin:
		return "01JCCCCCCCCCCCCCCCCCCCCC0D"
	case Customer1:
		return "01JEEEEEEEEEEEEEEEEEEE0D"
	case Customer2:
		return "01JGGGGGGGGGGGGGGGGGGGG0D"
	}
	return "01JBBBBBBBBBBBBBBBBBBBBB0D"
}

// readerPrefixes: a repository method starting with one of these only
// reads. Everything else counts as a write.
var readerPrefixes = []string{
	"Find", "Get", "List", "Count", "Exists", "Has", "Search", "Sum", "Lookup", "Load",
	"Is", "All", "Latest", "Recent", "Total", "Read", "Resolve", "Stats", "Top", "Last",
	"First", "By", "Query", "Fetch", "Peek", "Names", "IDs", "Usage", "Distinct", "Max", "Min",
}

// IsReader reports whether a repository method only reads.
func IsReader(method string) bool {
	for _, p := range readerPrefixes {
		if strings.HasPrefix(method, p) {
			return true
		}
	}
	return false
}

// overrides answer the calls the auth path makes, so a request acts as the
// account whose token it sends.
var overrides = map[string]func(w *World, args []any, results []any){
	"UserAPITokenRepository.FindByHash": func(_ *World, args []any, results []any) {
		hash, _ := args[1].(string)
		for _, u := range []string{UserA, UserB, Admin, Reseller1, Reseller2} {
			if middleware.HashUserAPIToken(Token(u)) == hash {
				*results[0].(**models.UserAPIToken) = &models.UserAPIToken{ID: "tok" + u, UserID: u, CreatedAt: time.Now()}
				return
			}
		}
		*results[1].(*error) = repository.ErrNotFound
	},
	"UserAPITokenRepository.BumpLastUsed": func(*World, []any, []any) {},
	"UserRepository.FindByKratosIdentityID": func(_ *World, args []any, results []any) {
		identityID, _ := args[1].(string)
		id := strings.TrimPrefix(identityID, "kratos-")
		*results[0].(**models.User) = &models.User{ID: id, IsReseller: id == Reseller1 || id == Reseller2}
	},
}

// call is what every generated fake method does.
func (w *World) call(iface, method string, names []string, args []any, results []any) {
	key := iface + "." + method
	if o := overrides[key]; o != nil {
		o(w, args, results)
		return
	}
	w.record(Call{Kind: "repo", Name: key, Args: argsJSON(args), Mutator: !IsReader(method)})
	if key == "WebPushSubscriptionRepository.FindByEndpoint" && w.BWebPushEndpoint != "" {
		endpoint, _ := args[1].(string)
		if endpoint != w.BWebPushEndpoint {
			*results[1].(*error) = repository.ErrNotFound
			return
		}
	}
	if strings.Contains(argsJSON(args), MissingPrefix) {
		// An id that does not exist: lookups find nothing, other calls
		// return zero values.
		for _, r := range results {
			if e, ok := r.(*error); ok && (strings.HasPrefix(method, "Find") || strings.HasPrefix(method, "Get")) {
				*e = repository.ErrNotFound
			}
		}
		return
	}
	owner, id, mixed := ownerAndID(names, args)
	if mixed {
		// A lookup scoped to one account for another account's row: the
		// real repository finds nothing.
		for _, r := range results {
			if e, ok := r.(*error); ok && (strings.HasPrefix(method, "Find") || strings.HasPrefix(method, "Get")) {
				*e = repository.ErrNotFound
			}
		}
		return
	}
	for _, r := range results {
		w.fill(reflect.ValueOf(r).Elem(), owner, id)
	}
}

func argsJSON(args []any) string {
	var keep []any
	for _, a := range args {
		if _, ok := a.(context.Context); ok {
			continue
		}
		keep = append(keep, a)
	}
	b, err := json.Marshal(keep)
	if err != nil {
		return fmt.Sprintf("%+v", keep)
	}
	return string(b)
}

// ownerOf is the account an id belongs to, by its prefix ("" for none).
func ownerOf(s string) string {
	switch {
	case strings.HasPrefix(s, "01JA"):
		return UserA
	case strings.HasPrefix(s, BPrefix):
		return UserB
	case strings.HasPrefix(s, "01JC"):
		return Admin
	case strings.HasPrefix(s, "01JD"):
		return Reseller1
	case strings.HasPrefix(s, "01JE"):
		return Customer1
	case strings.HasPrefix(s, "01JF"):
		return Reseller2
	case strings.HasPrefix(s, "01JG"):
		return Customer2
	}
	return ""
}

// ownerAndID reads a call's arguments: whose rows it asks for (A, the admin,
// B, or "" when nothing names an owner), the row id it names, if any, and
// whether it names two different accounts (a scoped lookup that misses).
func ownerAndID(names []string, args []any) (owner, id string, mixed bool) {
	strs := func(a any) []string {
		switch v := a.(type) {
		case string:
			return []string{v}
		case []string:
			return v
		}
		return nil
	}
	seen := map[string]bool{}
	for i, a := range args {
		for _, s := range strs(a) {
			if o := ownerOf(s); o != "" {
				seen[o] = true
			}
		}
		if id == "" && i < len(names) {
			if s, ok := a.(string); ok && isIDParam(names[i]) {
				id = s
			}
		}
	}
	switch {
	case seen[UserA] && seen[UserB]:
		return UserA, id, true
	case seen[Customer1] && seen[Customer2]:
		return Customer1, id, true
	case seen[UserA]:
		owner = UserA
	case seen[UserB]:
		owner = UserB
	case seen[Admin]:
		owner = Admin
	case seen[Customer1]:
		owner = Customer1
	case seen[Customer2]:
		owner = Customer2
	case seen[Reseller1]:
		owner = Reseller1
	case seen[Reseller2]:
		owner = Reseller2
	}
	return owner, id, false
}

func isIDParam(name string) bool {
	switch strings.ToLower(name) {
	case "userid", "ownerid", "uid", "owneruserid":
		return false
	}
	return name == "id" || strings.HasSuffix(name, "ID") || strings.HasSuffix(name, "Id")
}

var timeType = reflect.TypeOf(time.Time{})

// fill gives a result its value: rows of the owner the call named (B when
// it named none), plain zero values for everything else.
func (w *World) fill(v reflect.Value, owner, id string) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.Type().Elem().Kind() == reflect.Struct && v.Type().Elem() != timeType {
			p := reflect.New(v.Type().Elem())
			w.fillStruct(p.Elem(), owner, id)
			v.Set(p)
		}
	case reflect.Struct:
		if v.Type() != timeType {
			w.fillStruct(v, owner, id)
		}
	case reflect.Slice:
		et := v.Type().Elem()
		isRow := et.Kind() == reflect.Struct || (et.Kind() == reflect.Pointer && et.Elem().Kind() == reflect.Struct)
		if isRow && et != timeType {
			s := reflect.MakeSlice(v.Type(), 1, 1)
			w.fill(s.Index(0), owner, "")
			v.Set(s)
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	}
}

// enumFields are left empty even in B's rows: handlers branch on them, and
// a marker there only breaks the owner's own run.
var enumFields = map[string]bool{
	"Status": true, "State": true, "Runtime": true, "AppType": true, "Type": true, "Kind": true,
	"Role": true, "Mode": true, "Engine": true, "Source": true, "Format": true, "Protocol": true,
	"Method": true, "Action": true, "Severity": true, "Category": true, "Provider": true,
	"Driver": true, "Charset": true, "Collation": true, "Encoding": true, "PHPVersion": true,
	"PythonVersion": true, "Version": true, "Scope": true, "Visibility": true, "Policy": true,
}

func ownerField(name string) bool {
	return name == "UserID" || name == "OwnerID" || name == "OwnerUserID"
}

// owned reports whether rows of this type belong to an account.
func owned(t reflect.Type) bool {
	if t.Name() == "User" {
		return true
	}
	for i := 0; i < t.NumField(); i++ {
		if n := t.Field(i).Name; ownerField(n) || n == "DomainID" {
			return true
		}
	}
	return false
}

// switchedOn are the settings and package types whose flags a test needs on:
// a module or plan feature that is off refuses owner and stranger alike, and
// then the route proves nothing.
var switchedOn = map[string]bool{"ServerSettings": true, "HostingPackage": true}

// staysOff are flags of those types that restrict when on.
var staysOff = map[string]bool{"TenantBackupWindowEnforce": true, "SupportChatNoticeDismissed": true}

// valueFor is a string field's value in a row the owner owns: the same shape
// for every owner, so A's and B's runs differ only in whose row it is.
func valueFor(owner, field string) string {
	p := "nobody"
	switch owner {
	case UserA:
		p = "aown"
	case UserB:
		p = Marker
	case Admin:
		p = "cadm"
	case Customer1:
		p = "cust1"
	case Customer2:
		p = "cust2"
	}
	switch field {
	case "Name", "Domain", "DomainName", "Hostname", "FQDN", "Host":
		return p + "-" + strings.ToLower(field) + ".test"
	case "Email", "Address":
		return p + "@" + p + ".test"
	case "Username", "Login", "LinuxUser", "SystemUser":
		return p + "user"
	}
	return p + "-" + strings.ToLower(field)
}

func (w *World) fillStruct(v reflect.Value, owner, id string) {
	t := v.Type()
	isOwned := owned(t)
	if switchedOn[t.Name()] {
		for i := 0; i < t.NumField(); i++ {
			if fv := v.Field(i); fv.Kind() == reflect.Bool && fv.CanSet() && !staysOff[t.Field(i).Name] {
				fv.SetBool(true)
			}
		}
	}
	if isOwned && owner == "" {
		owner = UserB // a row nobody asked for by owner is another tenant's
	}
	if t.Name() == "User" && id != "" {
		owner = ownerOf(id)
		if owner == "" {
			owner = UserB
		}
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		fv := v.Field(i)
		if !f.IsExported() || !fv.CanSet() {
			continue
		}
		switch {
		case f.Name == "ID" && fv.Kind() == reflect.String:
			if id != "" {
				fv.SetString(id)
			} else {
				fv.SetString(w.newID(owner))
			}
		case ownerField(f.Name) && fv.Kind() == reflect.String:
			if owner != "" {
				fv.SetString(owner)
			}
		case ownerField(f.Name) && fv.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.String && owner != "":
			s := owner
			fv.Set(reflect.ValueOf(&s))
		case f.Name == "DomainID" && fv.Kind() == reflect.String && owner != "":
			fv.SetString(domainOf(owner))
		case f.Name == "PackageID" && fv.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.String && owner != "":
			pkg := w.newID(owner)
			fv.Set(reflect.ValueOf(&pkg))
		case !isOwned || enumFields[f.Name] || strings.HasSuffix(f.Name, "ID"):
		case fv.Kind() == reflect.String:
			fv.SetString(valueFor(owner, f.Name))
		case fv.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.String:
			val := valueFor(owner, f.Name)
			fv.Set(reflect.ValueOf(&val))
		}
	}
	if t.Name() == "Domain" && w.VerifiedDomains {
		if status := v.FieldByName("OwnershipStatus"); status.IsValid() && status.CanSet() && status.Kind() == reflect.String {
			status.SetString(models.OwnershipVerified)
		}
	}
	if f := v.FieldByName("IsAdmin"); f.IsValid() && f.Kind() == reflect.Bool && f.CanSet() {
		f.SetBool(v.FieldByName("ID").IsValid() && v.FieldByName("ID").String() == Admin)
	}
	if t.Name() == "User" {
		idField := v.FieldByName("ID")
		if idField.IsValid() && idField.Kind() == reflect.String {
			userID := idField.String()
			if f := v.FieldByName("IsReseller"); f.IsValid() && f.Kind() == reflect.Bool && f.CanSet() {
				f.SetBool(userID == Reseller1 || userID == Reseller2)
			}
			var parentID string
			switch userID {
			case Customer1:
				parentID = Reseller1
			case Customer2:
				parentID = Reseller2
			}
			if parentID != "" {
				if f := v.FieldByName("ParentUserID"); f.IsValid() && f.CanSet() && f.Kind() == reflect.Pointer {
					f.Set(reflect.ValueOf(&parentID))
				}
			}
		}
	}
}
