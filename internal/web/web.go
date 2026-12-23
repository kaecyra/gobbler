// Package web is the HTTP server: the chi router, shared middleware, the
// health check and the embedded static assets. Feature pages live in
// subpackages under internal/web, each mounted from routes.go, and share the
// layout package (ADR-00012).
package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apicatalog "github.com/kaecyra/gobbler/internal/api/catalog"
	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiingest "github.com/kaecyra/gobbler/internal/api/ingest"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	apishop "github.com/kaecyra/gobbler/internal/api/shopping"
	"github.com/kaecyra/gobbler/internal/apikey"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/llm/router"
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/mcp"
	"github.com/kaecyra/gobbler/internal/media"
	"github.com/kaecyra/gobbler/internal/oauth"
	"github.com/kaecyra/gobbler/internal/ratelimit"
	"github.com/kaecyra/gobbler/internal/session"
	"github.com/kaecyra/gobbler/internal/video"
	"github.com/kaecyra/gobbler/internal/web/canada"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/nonmember"
	"github.com/kaecyra/gobbler/internal/web/settings"
	"github.com/kaecyra/gobbler/internal/web/signin"
)

// Identity establishes the identity of every request, refusing one without
// an identity unless public says its path is public. *auth.Authenticator
// satisfies it.
type Identity interface {
	Middleware(public func(path string) bool) func(http.Handler) http.Handler
}

// Deps is everything the server and the feature packages mounted on it need.
type Deps struct {
	Config config.Config
	DB     *sql.DB
	// Auth establishes identity on every request but the public paths
	// (layout.IsPublic, ADR-00029), where it is optional.
	Auth Identity
	// SignIn serves sign-in, its callback and sign-out (ADR-00030). It is
	// required when sign-in is configured (Config.OIDC.Configured) and must
	// be nil otherwise; with it the header offers "Sign in" and "Sign out".
	SignIn *signin.Service
	// Sessions has removing a member, or leaving, end that person's
	// sessions in the same transaction (ADR-00030). It is required exactly
	// when SignIn is set.
	Sessions *session.Store
	// Logger receives request logs; the default is slog.Default().
	Logger *slog.Logger
	// HealthDetails, when set, adds its entries to the health response under
	// "details". The health route is unauthenticated, so these must not carry
	// anything sensitive.
	HealthDetails func(ctx context.Context) map[string]string
	// Backup reads the backup's status, from the backup task's runs
	// (ADR-00061), for the deployment page and the operator overview.
	// Without it the operator pages answer 500.
	Backup settings.BackupReader
	// BackupSecrets are the credential values redacted from the backup error
	// the settings page shows.
	BackupSecrets []string
	// Integrations are the integration secrets the deployment page lists
	// and edits (ADR-00057). The zero value shows none.
	Integrations settings.Integrations
	// Mail emails invitations (ADR-00055). Nil means invitations are only
	// created.
	Mail apihouseholds.Mailer
	// LLM is the LLM provider photo and text ingestion call (ADR-00007,
	// ADR-00056). Nil means none: drafts below the threshold are only flagged.
	LLM apiingest.Provider
	// Descriptions reads a YouTube video's description when a YouTube link is
	// ingested (ADR-00054). Nil means the lookup is off.
	Descriptions apiingest.DescriptionSource
	// LLMUsage and PriceSync serve the operator's LLM usage page (ADR-00058):
	// the store the router records into, and the syncer the daily job and the
	// page's "Sync now" share. Nil means a store over DB, and a syncer over it
	// that reads the configured OpenRouter.
	LLMUsage  *llmusage.Store
	PriceSync *llmusage.Syncer
	// Avatars runs avatar uploads (ADR-00033). It is required: the server
	// builds it over the configured media store and resumes interrupted jobs
	// before mounting the pages, and a nil one would mean a store chosen here,
	// not by the configuration.
	Avatars *apiprofile.Avatars
	// MCPVerifier checks the bearer credential of the MCP endpoint (ADR-00034).
	// Nil means API keys (ADR-00031) and OAuth access tokens (ADR-00034).
	MCPVerifier mcp.Verifier
	// CompleteIngredients is called after every request that may have written
	// something, to have new ingredients completed (ADR-00064). It must return
	// quickly. Nil does nothing.
	CompleteIngredients func(ctx context.Context)
	// Media is the store recipe pictures and draft candidates are read from
	// and deleted with a household (ADR-00039). Nil means the store the
	// configuration asks for (media.New), which is the one avatars use.
	Media media.Store
	// Pictures is the picture service the draft store, the review screen and
	// the picture routes share. Nil means one over DB and Media.
	Pictures *apirecipes.Pictures
	// Recipes is the recipe service the recipe screens share (ADR-00043). Nil
	// means one over DB, Media and Pictures.
	Recipes *apirecipes.Service
	// Catalog is the catalog service the recipe screens, the catalog page and
	// the operator's New ingredients page share, speaking for the Caller of each
	// request (ADR-00043). Nil means one over DB.
	Catalog *apicatalog.Bound
	// Profile is the profile service the profile pages and the header avatar
	// share (ADR-00043). Nil means one over DB, Avatars and Sessions.
	Profile *apiprofile.Service
}

// New builds the router. Middleware order is fixed here: request logging, then
// panic recovery, then (with sign-in) the layout's sign-in marker, then
// authentication, then household membership
// (ADR-00018), then cross-origin protection (ADR-00016), then the handlers.
// Logging is outermost so refused requests (unauthenticated, not a member or
// cross-origin) and recovered panics (logged as 500) each get an access line,
// and the handlers never run for any kind of refusal.
func New(d Deps) (http.Handler, error) {
	return newRouter(d)
}

func newRouter(d Deps) (*chi.Mux, error) {
	if d.Auth == nil {
		return nil, errors.New("web: an authenticator is required")
	}
	if d.DB == nil {
		return nil, errors.New("web: a database is required")
	}
	if d.Avatars == nil {
		return nil, errors.New("web: the avatar service is required")
	}
	if d.Config.OIDC.Configured() != (d.SignIn != nil) {
		return nil, errors.New("web: the sign-in routes are required exactly when sign-in is configured")
	}
	if (d.SignIn != nil) != (d.Sessions != nil) {
		// Without the store, removing a member would leave their sessions
		// alive (ADR-00030).
		return nil, errors.New("web: the session store is required exactly when sign-in is mounted")
	}
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}

	if d.MCPVerifier == nil {
		d.MCPVerifier = mcp.OAuthVerifier{Tokens: oauth.New(d.DB), Next: mcp.KeyVerifier{Keys: apikey.New(d.DB)}}
	}
	if d.Media == nil {
		m, err := media.New(d.Config)
		if err != nil {
			return nil, fmt.Errorf("web: open media storage: %w", err)
		}
		d.Media = m
	}
	if d.Pictures == nil {
		d.Pictures = apirecipes.NewPictures(d.DB, d.Media, apirecipes.NewStore(d.DB), d.Config.Ingestion, d.Logger)
	}
	if d.Recipes == nil {
		svc, err := apirecipes.New(apirecipes.Deps{
			Recipes: apirecipes.NewStore(d.DB), Catalog: apicatalog.NewStore(d.DB), Members: apihouseholds.NewStore(d.DB),
			Pictures: d.Pictures, Reaper: apirecipes.NewReaper(d.Media, d.Logger),
			Thumbnails: video.NewFetcherAt(d.Config.Video.ThumbnailHost),
		})
		if err != nil {
			return nil, fmt.Errorf("web: build the recipe service: %w", err)
		}
		d.Recipes = svc
	}

	if d.Catalog == nil {
		cat, rec := apicatalog.NewStore(d.DB), apirecipes.NewStore(d.DB)
		// The operator's decisions merge ingredients, which re-points the rows
		// the recipe and shopping stores own.
		rec.RegisterMergeHooks(cat)
		apishop.NewStore(d.DB, rec, cat).RegisterMergeHooks(cat)
		svc, err := apicatalog.New(apicatalog.Deps{
			Catalog: cat, Members: apihouseholds.NewStore(d.DB), Operators: d.Config.Operator, Uses: rec, Completing: textAvailable(d.LLM),
		})
		if err != nil {
			return nil, fmt.Errorf("web: build the catalog service: %w", err)
		}
		d.Catalog = svc.Bind(caller.FromContext)
	}

	if d.Profile == nil {
		svc, err := newProfileService(d)
		if err != nil {
			return nil, fmt.Errorf("web: build the profile service: %w", err)
		}
		d.Profile = svc
	}

	// No LLM call runs for a suspended household (ADR-00062). The membership
	// check already refuses its members' requests; this holds for any path to
	// the provider that carries the household.
	d.LLM = router.RefuseSuspended(d.LLM, apihouseholds.NewStore(d.DB))

	var members memberLookup = apihouseholds.NewStore(d.DB)
	if d.Config.Server.DevAuthBypass {
		members = &devSeeded{store: apihouseholds.NewStore(d.DB)}
	}

	r := chi.NewRouter()
	// No trusted origins and no bypass patterns: no handler opts out (ADR-00016).
	cop := http.NewCrossOriginProtection()
	// First, so everything below, the session list and the OAuth limits
	// included, sees one client address (ADR-00036). The access log keeps the
	// connection's own address (remote_addr).
	r.Use(ratelimit.ResolveClient(d.Config.Server.TrustedProxies))
	r.Use(requestLogger(log), recoverer(log))
	if d.SignIn != nil {
		// Before identity, so the pages that refuse a request show it too.
		r.Use(markSignIn)
	}
	r.Use(onSession(d.Auth.Middleware(layout.IsPublic)), onBearer(siteOf(d.Config), mcp.Bearer(d.MCPVerifier, log)), membership(members, d.Config.Operator), cop.Handler)
	r.Use(avatarSource(d.Profile, log), waitingCounts(d.Recipes, d.Catalog, log), admitOnce, completeAfterWrites(d.CompleteIngredients))
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		layout.WriteError(w, r, layout.ErrNotFound)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})

	r.Get(HealthPath, healthHandler(d.HealthDetails))
	r.Mount(nonmember.Pattern, nonmember.Routes())
	r.Get(canada.Pattern, canada.Handler)
	if d.SignIn != nil {
		r.Get(layout.SignInPath, d.SignIn.SignIn)
		r.Get(layout.CallbackPath, d.SignIn.Callback)
		r.Post(layout.SignOutPath, d.SignIn.SignOut)
	}
	r.Handle("/static/*", staticHandler())
	mountFeatures(r, d)
	return r, nil
}

// textAvailable reports whether p can take a text call now: whether new
// ingredients are being completed (ADR-00064).
func textAvailable(p apiingest.Provider) func(ctx context.Context) bool {
	return func(ctx context.Context) bool {
		a, ok := p.(apiingest.Availability)
		return ok && a.Available(ctx, apiingest.TaskText)
	}
}

// markSignIn tells the layout that people sign in to this deployment, so the
// header offers sign-in and sign-out (layout.WithSignIn).
func markSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(layout.WithSignIn(r.Context())))
	})
}

// staticHandler serves the embedded assets under /static/, each with an ETag
// from its bytes (layout.SetAssetCache).
func staticHandler() http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic("embedded static directory missing: " + err.Error())
	}
	etags := map[string]string{}
	err = fs.WalkDir(sub, ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		body, err := fs.ReadFile(sub, name)
		if err != nil {
			return err
		}
		etags[name] = layout.AssetETag(body)
		return nil
	})
	if err != nil {
		panic("embedded static directory unreadable: " + err.Error())
	}
	files := http.StripPrefix("/static/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// FileServerFS lists directories; only files are served. Clean the
		// path the way the file server does, or "/static/././" slips past.
		name := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/static/")), "/")
		if name == "" {
			name = "."
		}
		if info, err := fs.Stat(sub, name); err == nil && info.IsDir() {
			layout.WriteError(w, r, layout.ErrNotFound)
			return
		}
		if etag, ok := etags[name]; ok {
			layout.SetAssetCache(w.Header(), etag)
		}
		files.ServeHTTP(w, r)
	})
}
