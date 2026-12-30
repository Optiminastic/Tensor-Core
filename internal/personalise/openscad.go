// Package personalise turns an order's personalisation text into a printable
// model, with no designer and no CAD application in the loop.
//
// The shop's masters are Fusion 360 files, which cannot be driven headlessly -
// so each personalisable product gets an OpenSCAD template here instead,
// authored from the product's own Fusion sketch. Rendering is then a process
// call: text in, STL out, which is what lets an order flow straight through to
// the slicer.
//
// It also replaces the manual Bambu Studio step. A Dual Name Plank's geometry
// grows with the text, and every order was being resized by hand to
// 200x50x40 with "uniform scale" unticked. The templates carry an OUT_X/Y/Z
// block that applies exactly that scaling at render time, so the STL comes out
// at the finished size and nothing has to open the slicer's GUI.
package personalise

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed templates/*.scad
var templates embed.FS

// ErrNoTemplate means the product has no OpenSCAD template yet, so its model
// still has to be made by hand. Callers treat it as "not automatable", not as
// a failure to fix at runtime.
var ErrNoTemplate = errors.New("no personalisation template for this product")

// ErrEmptyModel means the render succeeded and drew nothing.
//
// Not a failure by itself. A template that does not branch on PART, or spells
// a piece differently from the scheme, answers with nothing - and so does a
// piece the order genuinely did not buy, like the mirror's verified tick. The
// two look identical from here, so this says only WHAT happened and leaves
// which one it is to the caller, who knows whether that piece was declared
// optional.
var ErrEmptyModel = errors.New("openscad produced an empty model")

// DefaultTimeout bounds one render.
//
// Measured, not guessed: a Dual Name Plank takes 22-25s on this hardware, and
// the cost is dominated by a CGAL intersection whose size grows with the letter
// count. 180s leaves room for a longer name on a slower machine while still
// catching a template bug - a runaway loop or an unreachable import - rather
// than letting it hold a worker indefinitely.
const DefaultTimeout = 180 * time.Second

// TemplateLoader supplies a template's source from somewhere other than the
// binary, so a shop can replace one without a deploy.
//
// Returning ok=false means "no override" and is the normal answer - the
// renderer then falls back to the embedded copy, which is how this behaved
// before overrides existed. An ERROR is different and is reported: it means an
// override exists but could not be fetched, and quietly rendering the old shape
// instead would print the wrong product while looking like success.
type TemplateLoader func(ctx context.Context, key string) (source []byte, ok bool, err error)

// Renderer runs OpenSCAD. Safe for concurrent use: every render works in its
// own temporary directory and shares nothing but the configuration.
type Renderer struct {
	bin      string
	assetDir string
	timeout  time.Duration
	loadTmpl TemplateLoader
	// loadFonts supplies uploaded faces (fonts.go). Nil means none, which is
	// how every render behaved before fonts could be uploaded.
	loadFonts FontLoader
	// version is the binary's own version, read once and shared with every
	// clone WithTemplateLoader makes. A pointer so the clone stays a plain
	// struct copy. See version.go.
	version *versionCache
}

// WithTemplateLoader returns a Renderer that prefers uploaded templates.
//
// A copy rather than a mutation: NewRenderer is called once at startup and the
// result is shared across workers, so changing it in place would be a data race
// against every render already running.
func (r *Renderer) WithTemplateLoader(load TemplateLoader) *Renderer {
	clone := *r
	clone.loadTmpl = load
	return &clone
}

// NewRenderer builds a Renderer. bin is the OpenSCAD executable (looked up on
// PATH when it is just a name); assetDir is where the products' own STL parts
// live - the hearts, frames and other pieces a template imports.
func NewRenderer(bin, assetDir string, timeout time.Duration) *Renderer {
	if bin == "" {
		bin = "openscad"
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Renderer{
		bin: bin, assetDir: assetDir, timeout: timeout,
		version: &versionCache{},
	}
}

// Available reports whether OpenSCAD can actually be run.
//
// Checked before enqueuing rather than at render time so a service without
// OpenSCAD installed says "not configured" once, instead of failing every job
// with an exec error that reads like a template problem.
func (r *Renderer) Available() bool {
	if filepath.IsAbs(r.bin) {
		// An absolute path is not on PATH by definition - LookPath would
		// reject a perfectly good binary. This is the normal case on Windows,
		// where OpenSCAD installs to Program Files and is never added to PATH.
		info, err := os.Stat(r.bin)
		return err == nil && !info.IsDir()
	}
	_, err := exec.LookPath(r.bin)
	return err == nil
}

// AssetPath resolves one of the shop's STL parts inside the asset directory.
// Empty when no asset directory is configured, which templates read as "draw
// nothing" rather than failing.
func (r *Renderer) AssetPath(name string) string {
	if r.assetDir == "" || name == "" {
		return ""
	}
	return filepath.Join(r.assetDir, name)
}

// stageAssets copies the asset directory beside the template about to render.
//
// A template imports its parts by relative name - `import("decoration.stl")`,
// which OpenSCAD resolves against the .scad's own directory. Every render gets
// a fresh temporary directory holding nothing but the .scad, so that import
// found nothing and the part came out EMPTY, with OpenSCAD exiting 0 and
// saying nothing. The keychain's own notes warn about exactly this.
//
// Copied rather than symlinked, which Windows will not do without a privilege,
// and rather than rendering in the asset directory itself, which would let two
// concurrent renders of the same template overwrite each other's output.
//
// One level deep, plus a fonts/ subdirectory. Deep enough for the parts a
// template imports and the faces it names; shallow enough that a stray folder
// of STLs beside them is not copied on every render.
//
// A top-level file is copied only when the template's source names it. The
// Love Vase blanks are about 14 MB, and copying them beside every keychain
// and plank render would cost each one that much disk and time for a file it
// never opens. A template imports a part by its literal name -
// `import("decoration.stl")`, `VASE_FILE = "love_vase_big.3mf"` - so the name
// is in the source whenever the part is used.
func (r *Renderer) stageAssets(dir string, source []byte) error {
	if r.assetDir == "" {
		return nil
	}
	entries, err := os.ReadDir(r.assetDir)
	if err != nil {
		// Configured and unreadable is worth reporting: a template that needs
		// its parts would otherwise render an incomplete model successfully.
		return fmt.Errorf("read asset directory %s: %w", r.assetDir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			if e.Name() == fontDirName {
				if err := copyDir(
					filepath.Join(r.assetDir, e.Name()), filepath.Join(dir, e.Name()),
				); err != nil {
					return err
				}
			}
			continue
		}
		if !bytes.Contains(source, []byte(e.Name())) {
			continue
		}
		if err := copyFile(
			filepath.Join(r.assetDir, e.Name()), filepath.Join(dir, e.Name()),
		); err != nil {
			return err
		}
	}
	return nil
}

// fontDirName is the subdirectory of the asset directory holding the faces
// templates name.
//
// It is pointed at with OPENSCAD_FONT_PATH rather than installed system-wide,
// because fontconfig SUBSTITUTES a missing family rather than failing: a
// template asking for Lobster on a machine without it renders in whatever
// fontconfig picks, successfully, and nobody finds out until the print is in
// somebody's hand.
const fontDirName = "fonts"

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read asset %s: %w", filepath.Base(src), err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return fmt.Errorf("stage asset %s: %w", filepath.Base(src), err)
	}
	return nil
}

func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// RenderSTL renders one template with the given parameters and returns the STL
// bytes. Parameters are passed as OpenSCAD literals: quote strings with
// Quote before putting them in the map.
func (r *Renderer) RenderSTL(ctx context.Context, template string, params map[string]string) ([]byte, error) {
	return r.render(ctx, template, params, "stl", nil)
}

// Render3MF renders the whole model once, IN ITS OWN COLOURS.
//
// RenderSTL is one piece at a time and colourless - STL has no colour at all -
// so the colours have to be stamped on afterwards from the registry. A file
// that computes its own colours from an order field (`colors = "Gold &
// Black"`) cannot be described that way without restating every scheme in
// the registry, per SKU. Here OpenSCAD writes each color() as its own object
// with its colour attached, and the file's own choice is the print's.
//
// lazy-union is what keeps the colours apart: without it OpenSCAD unions
// every top-level object into one mesh and one colour.
func (r *Renderer) Render3MF(ctx context.Context, template string, params map[string]string) ([]byte, error) {
	return r.render(ctx, template, params, "3mf", []string{"--enable", "lazy-union"})
}

// RenderPNG renders the same model as a picture, for showing an operator what
// the customer will receive before anything is printed. Same template and same
// parameters as RenderSTL, so the preview cannot drift from the file that goes
// to the printer.
func (r *Renderer) RenderPNG(ctx context.Context, template string, params map[string]string, width, height int) ([]byte, error) {
	if width <= 0 || height <= 0 {
		width, height = 900, 600
	}
	return r.render(ctx, template, params, "png", []string{
		"--imgsize=" + strconv.Itoa(width) + "," + strconv.Itoa(height),
		"--viewall", "--autocenter",
		"--colorscheme=Tomorrow",
		// A shallow three-quarter view: raised text reads as raised, which a
		// straight-on view flattens away.
		"--camera=0,0,0,58,0,28,0",
	})
}

func (r *Renderer) render(
	ctx context.Context, template string, params map[string]string, ext string, extra []string,
) ([]byte, error) {
	source, err := r.templateSource(ctx, template)
	if err != nil {
		return nil, err
	}
	return r.renderSource(ctx, template, source, params, ext, extra)
}

// renderSource is render with the source already in hand - the template's
// own, or the template's with a few lines appended (see colour_solids.go).
// Everything else - assets, fonts, the version and textmetrics checks - is
// identical, so a modified source renders exactly as the template would.
func (r *Renderer) renderSource(
	ctx context.Context, template string, source []byte, params map[string]string, ext string, extra []string,
) ([]byte, error) {

	// THE FILE'S OWN SPELLING, before a single -D is written.
	//
	// Here rather than in each caller because every render goes through this
	// one function - the printed model, the customer's picture and the plank
	// path alike - and a caller that forgot would fail silently. See
	// AlignToSource for what the silence looked like.
	params = AlignToSource(source, params)

	// BEFORE anything is rendered. A template this binary cannot build does
	// not fail - it draws the template's own "wrong version" placard and
	// exits 0, which Tensor stored and batched for a printer once already.
	// See version.go.
	if err := r.checkRendererVersion(ctx, template, source); err != nil {
		return nil, err
	}

	// textmetrics IS AN EXPERIMENTAL FEATURE and is off unless asked for.
	//
	// Having a new enough OpenSCAD is not enough: 2026.09.12 answers
	// "Ignoring unknown function 'textmetrics'" without it, and the keychain
	// template then says so and carries on - "the name is drawn at the
	// reference height but NOT fitted to the heart". That is a quiet wrong
	// answer rather than a loud one. Measured on sc_keychain: the name
	// PRIYADARSHINI needs shrinking 44.9% to fit the 46mm heart, and without
	// the flag it is drawn full size and runs off the piece. Even a short name
	// is wrong - "M<heart>B" came out 26.77mm tall instead of 29.57mm.
	//
	// Safe to add unconditionally here because checkRendererVersion has
	// already refused anything older than 2022, and --enable did not exist
	// before that.
	if needsTextmetrics(source) {
		extra = append(extra, "--enable", "textmetrics")
	}

	dir, err := os.MkdirTemp("", "personalise-*")
	if err != nil {
		return nil, fmt.Errorf("scratch directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// The parts a template imports, beside it, before it runs. Without this an
	// import resolves to nothing and the piece is silently missing.
	if err := r.stageAssets(dir, source); err != nil {
		return nil, err
	}
	// Uploaded faces, for the families this template names that no worker
	// ships. Nothing is staged for a template whose fonts are all built in.
	if err := r.stageUploadedFonts(ctx, dir, source); err != nil {
		return nil, err
	}

	scadPath := filepath.Join(dir, template+".scad")
	if err := os.WriteFile(scadPath, source, 0o600); err != nil {
		return nil, fmt.Errorf("write template: %w", err)
	}
	outPath := filepath.Join(dir, template+"."+ext)

	args := make([]string, 0, len(params)*2+len(extra)+4)
	args = append(args, "-o", outPath)
	args = append(args, extra...)
	for name, value := range params {
		args = append(args, "-D", name+"="+value)
	}
	args = append(args, scadPath)

	runCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, r.bin, args...)
	// Named faces come from the staged fonts/ directory. Pointed at rather
	// than installed, because fontconfig substitutes a missing family instead
	// of failing - a template asking for Lobster on a machine without it
	// renders in something else, successfully.
	//
	// The directory exists only when the asset directory has a fonts/ folder
	// or a face was uploaded for this template, so a render with neither runs
	// exactly as it did.
	if fonts := filepath.Join(dir, fontDirName); r.assetDir != "" || r.loadFonts != nil {
		if info, err := os.Stat(fonts); err == nil && info.IsDir() {
			cmd.Env = append(os.Environ(), "OPENSCAD_FONT_PATH="+fonts)
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	// Checked before runErr, and the two context cases kept apart, matching
	// slicing.RunSlice. A killed subprocess reports "signal: killed", which
	// blames the template for what was actually a deadline - and a cancelled
	// parent (a shutdown) must not be reported as a render failure at all.
	if runCtx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("openscad timed out after %s rendering %s", r.timeout, template)
	}
	if err := runCtx.Err(); err != nil {
		return nil, fmt.Errorf("render aborted before completing: %w", err)
	}
	if runErr != nil {
		// A SCRIPT THAT DREW NOTHING EXITS 1, exactly as a broken one does,
		// and writes no output file either way. Measured on OpenSCAD
		// 2026.09.12: `PART="tick"` against a template that only draws a tick
		// for an order that bought one exits 1, prints "Current top level
		// object is empty." and leaves the output path untouched.
		//
		// So the message is the only thing telling the two apart, and it has
		// to be read. The alternative is that a conditional piece is
		// indistinguishable from a typo in a piece name, which would mean
		// either failing every order that did not buy the piece or trusting
		// every empty render - a mirror printed with no badge, reported as a
		// success.
		//
		// Narrow on purpose: matched only when the output file is also
		// absent, so a template that somehow emits this line while producing
		// geometry is still a render, and anything else OpenSCAD exits 1 for
		// stays a plain failure naming its own last lines.
		if emptyTopLevel(stderr.String()) {
			if _, statErr := os.Stat(outPath); os.IsNotExist(statErr) {
				return nil, fmt.Errorf("%w: %s", ErrEmptyModel, lastLines(stderr.String()))
			}
		}
		return nil, fmt.Errorf("openscad: %w: %s", runErr, lastLines(stderr.String()))
	}

	out, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("read rendered model: %w", err)
	}
	if len(out) == 0 {
		// OpenSCAD exits 0 on an empty model, which would otherwise reach the
		// printer as a job that prints nothing.
		return nil, ErrEmptyModel
	}
	return out, nil
}

// Quote renders a Go string as an OpenSCAD string literal.
func Quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// lastLines keeps the tail of OpenSCAD's output - the part naming the failure -
// out of a log line that would otherwise carry the whole render trace.
func lastLines(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return strings.Join(lines, " | ")
}

// Source returns the .scad a key resolves to, by exactly the rule a render
// uses.
//
// Exported for the configuration side: a mapping is written against the
// variables a template declares, and "the template" has to mean the same file
// the renderer would pick - the uploaded override when there is one, the
// embedded copy otherwise. Reading the upload directly would answer correctly
// for an overridden key and not at all for an embedded one.
func (r *Renderer) Source(ctx context.Context, template string) ([]byte, error) {
	return r.templateSource(ctx, template)
}

// templateSource is the .scad to render: an uploaded override if there is one,
// else the copy compiled into this binary.
func (r *Renderer) templateSource(ctx context.Context, template string) ([]byte, error) {
	if r.loadTmpl != nil {
		source, ok, err := r.loadTmpl(ctx, template)
		if err != nil {
			// Deliberately fatal to this render. An override exists and could
			// not be read, so falling back would print the shape the shop
			// replaced - a wrong product that looks like a successful one.
			return nil, fmt.Errorf("load uploaded template %s: %w", template, err)
		}
		if ok {
			return source, nil
		}
	}
	source, err := templates.ReadFile("templates/" + template + ".scad")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrNoTemplate, template)
	}
	return source, nil
}

// emptyTopLevel reports whether OpenSCAD's own words say the script drew
// nothing.
//
// Reading a subprocess's English is not a thing to do lightly, and this is
// the only place it happens. There is no machine-readable signal for it: the
// exit status is 1 for this and for a syntax error alike, and no file is
// written in either case. The phrase has been stable across OpenSCAD's
// releases, and the match is on the part of it that carries the meaning
// rather than on the whole sentence, so a changed prefix or a full stop moved
// does not silently turn every absent piece back into a failed job.
func emptyTopLevel(stderr string) bool {
	return strings.Contains(strings.ToLower(stderr), "top level object is empty")
}
