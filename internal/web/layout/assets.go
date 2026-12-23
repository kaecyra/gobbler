package layout

// Asset URLs served from the embedded static directory by package web.
const (
	StylesheetPath = "/static/app.css"
	HTMXPath       = "/static/htmx.min.js"
	// ThemePath is the light/dark toggle. It loads in the head, without defer,
	// so a remembered dark choice is applied before the first paint.
	ThemePath = "/static/theme.js"
	// SuggestScriptPath and SuggestStylePath are the type-ahead suggestion
	// widget shared by the catalog and the recipe editor.
	SuggestScriptPath = "/static/suggest.js"
	SuggestStylePath  = "/static/suggest.css"
)

// Mascot drawings, one embedded SVG each (docs/ui/design.md, Mascots). Pages
// show them with an img tag; they are served cached like every static file.
const (
	MascotHeader     = "/static/img/gob.svg"
	MascotMixingBowl = "/static/img/gob-full-mixing-bowl.svg"
	MascotWhisk      = "/static/img/gob-whisk.svg"
	MascotHerbs      = "/static/img/gob-herbs.svg"
	MascotPie        = "/static/img/gob-full-pie.svg"
	MascotTasting    = "/static/img/gob-tasting.svg"
	MascotWink       = "/static/img/gob-wink.svg"
)

// The site's icon is the whisk mascot. Browser tabs take the drawing itself.
// TouchIconPath is the same drawing as an opaque 180px PNG for an iPad or
// iPhone home screen, which takes no SVG and shows transparency as black.
const (
	FaviconPath   = MascotWhisk
	TouchIconPath = "/static/img/apple-touch-icon.png"
)

// The repository the footer links, as a URL and as the text shown for it.
const (
	RepositoryURL     = "https://github.com/kaecyra/gobbler"
	RepositoryDisplay = "github.com/kaecyra/gobbler"
)

// Version is the release this binary was built from, the contents of the
// repository's VERSION file. The image build and make e2e set it at link time
// (-ldflags -X); any other build keeps devVersion.
var Version = devVersion

// devVersion is Version in a build with no release linked in.
const devVersion = "dev"

// versionLabel is the version as the footer shows it.
func versionLabel() string {
	if Version == devVersion {
		return "dev build"
	}
	return "v" + Version
}

// MakerURL is where the footer's "kaecyra" links: the maker's resume.
const MakerURL = "https://resume.timgunter.ca"
