package httpapi

// Replacing a product's OpenSCAD template without a deploy.
//
// The three plank templates are compiled into the binary, which makes them fast
// and impossible to lose - and impossible to change without a developer.
// templates/README.md records what that cost: the embedded copies drifted five
// days behind the shop's masters and nobody noticed until file sizes were
// compared.
//
// An upload here becomes the source the renderer uses. With no uploads the
// binary's own templates are used, exactly as before, so this adds a capability
// rather than changing a behaviour.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/personalise"
)

// maxTemplateBytes bounds an upload. The shop's own masters are 45 KB, but a
// design file can embed glyph tables and point data, and one passed a
// megabyte (2026-11-12); five megabytes is room for that and still refuses a
// 3MF sent to the wrong endpoint by mistake. Under the router's 8 MB
// multipart limit, so the size check here is what answers.
const maxTemplateBytes = 5 << 20

type templateResponse struct {
	Key        string    `json:"key"`
	Version    int32     `json:"version"`
	Filename   string    `json:"filename"`
	SizeBytes  int64     `json:"size_bytes"`
	UploadedBy string    `json:"uploaded_by"`
	Notes      *string   `json:"notes"`
	CreatedAt  time.Time `json:"created_at"`
	// Source says where the renderer will read this template from. "uploaded"
	// once somebody has replaced it; "embedded" while it still comes from the
	// binary. The distinction is the whole point of the page.
	Source string `json:"source"`
	// Kind is what the file is: "scad" for a template rendered for each order,
	// "3mf" for a ready model printed as it is.
	Kind string `json:"kind"`
	// Section is the heading this file is filed under on the Designs tab, or
	// empty when nobody has filed it - in which case the screen sorts it by
	// what UsedBy says it is actually for.
	//
	// A LABEL. Nothing in the render path reads it; see migration 0134.
	Section string `json:"section"`
	// SelfColoured says this file names its pieces and paints them itself, so
	// nothing about colour is configured for a SKU printing from it.
	SelfColoured bool `json:"self_coloured"`
	// UsedBy is every product and role this file serves, empty for a file
	// nothing links to.
	//
	// WITHOUT IT THE TAB IS A SHELF. A list of .scad files that does not say
	// what each one is for cannot answer the only question somebody standing
	// on it has - "is this the file that prints, or the one the customer is
	// shown?" - and the answer is not a property of the file: the same lotus
	// holder .scad is both, for the same product.
	UsedBy []templateUseResponse `json:"used_by"`
}

// templateUseResponse is one product's use of one file.
type templateUseResponse struct {
	ProductCode string `json:"product_code"`
	ProductName string `json:"product_name"`
	// Role is "body" for the file that prints, "preview" for the one drawn
	// into the customer's personalisation link and never put on a bed.
	Role string `json:"role"`
	// SKUs is how many of that product's colourways link it.
	SKUs int64 `json:"skus"`
}

// embeddedTemplateKeys are the templates this binary ships with.
//
// Listed so the Designs tab can show a key that nobody has uploaded yet - a
// page that only listed uploads would be empty on a fresh install and would
// look like the shop had no designs at all.
// The three per-heart-count keys are still listed although nothing renders
// from them: an upload against one is what a shop with a model still in the
// bucket would reach for, and a key that vanished from this page would look
// like the design had been deleted.
var embeddedTemplateKeys = []string{
	"dnp_heart_joinery", "dnp_charm_joinery",
	"dnp_with_no_heart", "dual_one_heart", "dnp_two_heart", "dnpf_without_heart",
}

func (s *Server) registerDesignTemplates(r *gin.Engine) {
	g := r.Group("/registry/templates")
	g.Use(s.guards.RequireUser())
	g.GET("", s.guards.RequirePermission(auth.ConfigRead.Key()), s.listDesignTemplates)
	g.GET("/:key/history", s.guards.RequirePermission(auth.ConfigRead.Key()), s.templateHistory)
	g.GET("/:key/params", s.guards.RequirePermission(auth.ConfigRead.Key()), s.templateParams)
	g.GET("/:key/file", s.guards.RequirePermission(auth.ConfigRead.Key()), s.downloadDesignTemplate)
	g.POST("/:key", s.guards.RequirePermission(auth.RegistryManage.Key()), s.uploadDesignTemplate)
	// Removing one - refused while any product still renders from it. See
	// design_template_delete.go.
	g.DELETE("/:key", s.guards.RequirePermission(auth.RegistryManage.Key()), s.deleteDesignTemplate)
	// Which heading it is filed under on the Designs tab - a label, and
	// nothing else reads it. See design_template_section.go.
	g.PATCH("/:key/section", s.guards.RequirePermission(auth.RegistryManage.Key()),
		s.setTemplateSection)
	// Whether this file states its own colours, in which case its pieces are
	// read from it - see design_template_self_colour.go.
	g.PATCH("/:key/self-colour", s.guards.RequirePermission(auth.RegistryManage.Key()),
		s.setTemplateSelfColour)
}

// uploadedTemplates is every template somebody has replaced, by lower-cased key.
//
// Shared by the templates list and the product panel so both answer "where will
// the renderer read this from" the same way. A page that disagreed with the
// renderer about which file prints would be worse than no page.
func (s *Server) uploadedTemplates(ctx context.Context) (map[string]templateResponse, error) {
	rows, err := s.store.Q.ListActiveTemplates(ctx)
	if err != nil {
		return nil, err
	}
	uploaded := make(map[string]templateResponse, len(rows))
	for _, t := range rows {
		uploaded[strings.ToLower(t.TemplateKey)] = templateResponse{
			Key: t.TemplateKey, Version: t.Version, Filename: t.Filename,
			SizeBytes: t.SizeBytes, UploadedBy: t.UploadedBy, Notes: t.Notes,
			CreatedAt: db.Time(t.CreatedAt), Source: "uploaded", Kind: templateKind(t.Filename),
		}
	}
	return uploaded, nil
}

// templatesForKeys resolves named keys to what actually prints them: the
// uploaded file where one exists, the embedded one otherwise. Order is the
// caller's, so a product lists its designs in variant order rather than
// whichever order the upload table happens to return.
func (s *Server) templatesForKeys(ctx context.Context, keys []string) ([]templateResponse, error) {
	uploaded, err := s.uploadedTemplates(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]templateResponse, 0, len(keys))
	for _, key := range keys {
		if t, ok := uploaded[strings.ToLower(key)]; ok {
			out = append(out, t)
			continue
		}
		out = append(out, templateResponse{Key: key, Source: "embedded", Kind: "scad"})
	}
	return out, nil
}

// templateUsage is what every design file is used for, by lower-cased key.
//
// Keyed the way uploadedTemplates is, because the two are merged row by row
// and a key that matched case-sensitively would leave "PWDH" and "pwdh"
// looking like two files - which is exactly the confusion the unique index on
// lower(template_key) exists to prevent.
func (s *Server) templateUsage(ctx context.Context) (map[string][]templateUseResponse, error) {
	rows, err := s.store.Q.ListTemplateUsage(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]templateUseResponse, len(rows))
	for _, r := range rows {
		out[r.TemplateKey] = append(out[r.TemplateKey], templateUseResponse{
			ProductCode: r.ProductCode, ProductName: r.ProductName,
			Role: r.Role, SKUs: r.SkuCount,
		})
	}
	return out, nil
}

func (s *Server) listDesignTemplates(c *gin.Context) {
	ctx := c.Request.Context()
	uploaded, err := s.uploadedTemplates(ctx)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not list design templates.")
		return
	}

	// One read for the whole table rather than one per row: the usage is a
	// grouped count over every active variant design, and the tab lists every
	// template there is.
	usage, err := s.templateUsage(ctx)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read what the files are used for.")
		return
	}
	sections := s.templateSectionsByKey(c)
	selfColoured := s.selfColouredKeys(c)
	for key, t := range uploaded {
		t.UsedBy = usage[key]
		t.Section = sections[key]
		t.SelfColoured = selfColoured[key]
		uploaded[key] = t
	}

	out := make([]templateResponse, 0, len(embeddedTemplateKeys)+len(uploaded))
	for _, key := range embeddedTemplateKeys {
		if t, ok := uploaded[key]; ok {
			out = append(out, t)
			delete(uploaded, key)
			continue
		}
		out = append(out, templateResponse{
			Key: key, Source: "embedded", Kind: "scad", UsedBy: usage[key], Section: sections[key],
			SelfColoured: selfColoured[key],
		})
	}
	// An upload for a key this binary does not ship is still real and still
	// used; hiding it would make a template render from a file the page denies
	// exists.
	//
	// In key order: ranging over the map gave a different order on every
	// load, so the registry's template dropdown reshuffled under the cursor
	// each time the page re-rendered.
	for _, key := range slices.Sorted(maps.Keys(uploaded)) {
		out = append(out, uploaded[key])
	}
	// ?page=N is the Designs tab's page: the merge is Go's, so it is cut here.
	if numbered, paged, ok := parseOffsetPage(c); !ok {
		return
	} else if paged {
		c.JSON(http.StatusOK, slicePage(out, numbered))
		return
	}
	c.JSON(http.StatusOK, out)
}

// templateParams lists the variables a template declares.
//
// What a product's field mapping is written AGAINST: somebody choosing where
// the customer's First Name goes needs to know NAME_L exists, and the only
// place that is recorded is the .scad. Typing it from memory produces a
// mapping that points at a variable the script never reads, which OpenSCAD
// accepts in silence - an unknown -D is a legal assignment nothing consumes.
//
// Resolved through the renderer rather than by reading the upload directly,
// so the answer is the file a render would actually use: the uploaded
// override when one exists, the embedded copy otherwise.
// downloadDesignTemplate serves the .scad a key renders from.
//
// WHAT THE RENDERER WOULD USE, not what was last uploaded: Source resolves the
// override where there is one and the embedded copy otherwise, so a key nobody
// has replaced still downloads. Reading the upload directly would answer for
// an overridden key and 404 for every other - which is most of them, and the
// ones somebody most needs a copy of to start editing.
//
// Guarded on ConfigRead, matching the rest of this router: a template is shop
// configuration, and the people who may read it are the people who may read
// the mapping written against it.
func (s *Server) downloadDesignTemplate(c *gin.Context) {
	key := strings.ToLower(strings.TrimSpace(c.Param("key")))
	if key == "" {
		detail(c, http.StatusUnprocessableEntity, "Name the template.")
		return
	}
	if s.renderer == nil {
		detail(c, http.StatusServiceUnavailable,
			"Model generation is not configured on this service, so templates cannot be read here.")
		return
	}

	source, err := s.renderer.Source(c.Request.Context(), key)
	if errors.Is(err, personalise.ErrNoTemplate) {
		detail(c, http.StatusNotFound, "No template is registered under that name.")
		return
	}
	if err != nil {
		obs.FromContext(c.Request.Context()).Error("could not read template source",
			"template", key, "error", err)
		detail(c, http.StatusInternalServerError, "Could not read that template.")
		return
	}

	// Named for the key, which is what it is called everywhere else - in the
	// registry, in a job's render params and in this router's own paths. A
	// browser default of "file" would leave a folder of downloads nobody can
	// tell apart.
	c.Header("Content-Disposition", `attachment; filename="`+key+`.scad"`)
	// text/plain rather than a made-up x-openscad type: browsers download it
	// on the Content-Disposition either way, and a type they recognise is one
	// they will also let somebody preview.
	c.Data(http.StatusOK, "text/plain; charset=utf-8", source)
}

func (s *Server) templateParams(c *gin.Context) {
	key := strings.ToLower(strings.TrimSpace(c.Param("key")))
	if key == "" {
		detail(c, http.StatusUnprocessableEntity, "Name the template.")
		return
	}
	if s.renderer == nil {
		// Model generation is off on this host - the API image has no
		// OpenSCAD. Saying so beats a 500 that reads like a bug.
		detail(c, http.StatusServiceUnavailable,
			"Model generation is not configured on this service, so templates cannot be read here.")
		return
	}

	source, err := s.renderer.Source(c.Request.Context(), key)
	if errors.Is(err, personalise.ErrNoTemplate) {
		detail(c, http.StatusNotFound, "No template is registered under that name.")
		return
	}
	if err != nil {
		obs.FromContext(c.Request.Context()).Error("could not read template source",
			"template", key, "error", err)
		detail(c, http.StatusInternalServerError, "Could not read that template.")
		return
	}
	// Never nil: an empty array renders as [] and a nil one as null, and the
	// caller is a dropdown that should be empty rather than broken.
	params := personalise.DeclaredParams(source)
	if params == nil {
		params = []personalise.Param{}
	}
	c.JSON(http.StatusOK, params)
}

func (s *Server) templateHistory(c *gin.Context) {
	rows, err := s.store.Q.ListTemplateHistory(c.Request.Context(), c.Param("key"))
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the template's history.")
		return
	}
	out := make([]templateResponse, 0, len(rows))
	for _, t := range rows {
		source := "superseded"
		if t.Status == "active" {
			source = "uploaded"
		}
		out = append(out, templateResponse{
			Key: t.TemplateKey, Version: t.Version, Filename: t.Filename,
			SizeBytes: t.SizeBytes, UploadedBy: t.UploadedBy, Notes: t.Notes,
			CreatedAt: db.Time(t.CreatedAt), Source: source,
		})
	}
	c.JSON(http.StatusOK, out)
}

// alwaysPassedParams is what the renderer sets on EVERY render, whatever the
// product. Exactly one thing: PART.
//
// Kept as a name here because the upload handler reads it, but the list itself
// lives in personalise beside the two plank vocabularies - one package decides
// what a template under a given key must declare, so this gate and
// cmd/loadtemplates cannot disagree about it.
//
// OUT_X/Y/Z are NOT here, though they were, and demanding them was a mistake
// that refused the first real product anybody tried to add. They come from
// personalise.Params.Args(), which is the plank path; the registry path builds
// its arguments from the product's own field mapping and never sets them. A
// gate has no business demanding variables the renderer does not pass - a
// template is free to declare them and have a mapping fill them, or to size
// itself and never mention them.
var alwaysPassedParams = personalise.AlwaysPassedTemplateParams

// requiredParamsFor says what a template under this key must declare.
//
// A plank key is driven by the DNP path, which passes the names too, and WHICH
// names depends on the key: the joinery template took over from the three
// per-heart-count files and is driven in its own vocabulary, so the gate asks
// it for the variables it actually has rather than the ones its predecessors
// had. Any other key is a registry product, driven by its field mapping.
func requiredParamsFor(key string) []string {
	return personalise.RequiredParamsForTemplate(key)
}

// uploadDesignTemplate stores a new .scad and makes it the one that renders.
func (s *Server) uploadDesignTemplate(c *gin.Context) {
	ctx := c.Request.Context()
	if !s.filesReady(c) {
		return
	}
	key := strings.ToLower(strings.TrimSpace(c.Param("key")))
	if key == "" || strings.ContainsAny(key, "/\\.") {
		detail(c, http.StatusBadRequest, "That is not a valid template key.")
		return
	}

	header, err := c.FormFile("file")
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "Attach the .scad or .3mf file to upload.")
		return
	}
	// Two kinds of design file: a .scad template rendered for each order, or
	// a .3mf ready model printed as it is (a product nobody personalises).
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if ext != ".scad" && ext != readyModelExt {
		detail(c, http.StatusUnprocessableEntity,
			"A design file is an OpenSCAD .scad template, or a ready-to-print .3mf for a "+
				"product nothing personalises.")
		return
	}
	if header.Size > maxTemplateBytes {
		detail(c, http.StatusUnprocessableEntity, "That template is larger than 5 MB.")
		return
	}

	src, err := header.Open()
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the uploaded file.")
		return
	}
	defer func() { _ = src.Close() }()
	source, err := io.ReadAll(io.LimitReader(src, maxTemplateBytes+1))
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the uploaded file.")
		return
	}
	if ext == readyModelExt {
		s.storeReadyModel(c, key, header.Filename, source)
		return
	}

	// Refused before it is stored, not after it has printed something. A
	// template that does not declare the parameters the renderer passes will
	// silently ignore them - producing a plank with no names on it, which looks
	// like a rendering bug rather than a bad upload.
	//
	// WHICH parameters depends on what is being replaced. Replacing one of the
	// four plank templates means the DNP render path will drive it, and that
	// path passes NAME_L and NAME_R unconditionally - so a replacement missing
	// them is the exact silent failure above.
	//
	// A template under a NEW key belongs to a product configured in the
	// registry, and its variables are whatever its own field mapping names. A
	// keychain has no NAME_R and demanding one would refuse every product that
	// is not a plank. The mapping enforces those; this only enforces PART,
	// which the renderer passes to everything.
	if missing := personalise.DeclaresAll(source, requiredParamsFor(key)); len(missing) > 0 {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf(
			"That template does not declare %s. Tensor renders every model twice, "+
				`once with PART="base" and once with PART="text", and colours the two `+
				"results separately - so a template that ignores PART comes out as the "+
				"same shape twice, overlapping, in two colours.",
			strings.Join(missing, ", ")))
		return
	}

	// A font the file names that no worker has and nobody uploaded would be
	// replaced by a substitute at render time - silently, with the outline
	// grown around the letters wrong too. Refused here, naming the family to
	// upload. Only NEW uploads are checked; stored templates are left alone.
	missingFonts, err := s.missingTemplateFonts(ctx, source)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not check the fonts this file uses.")
		return
	}
	if len(missingFonts) > 0 {
		detail(c, http.StatusUnprocessableEntity, missingFontsDetail(missingFonts))
		return
	}

	fileID := uuid.New()
	storageKey := fmt.Sprintf("templates/%s/%s.scad", key, fileID)
	if err := s.storage.Put(ctx, storageKey, bytes.NewReader(source),
		int64(len(source)), "application/x-openscad"); err != nil {
		obs.FromContext(ctx).Error("could not store a design template", "key", key, "error", err)
		detail(c, http.StatusBadGateway, "Could not store the template file.")
		return
	}

	actor := currentUserID(c)
	notes := strings.TrimSpace(c.PostForm("notes"))
	var notesPtr *string
	if notes != "" {
		notesPtr = &notes
	}

	var created gen.DesignTemplate
	err = s.store.InTx(ctx, func(q *gen.Queries) error {
		asset, err := q.InsertFileAsset(ctx, gen.InsertFileAssetParams{
			ID: fileID, Filename: header.Filename, ContentType: "application/x-openscad",
			SizeBytes: int64(len(source)), StorageKey: storageKey, UploadedBy: actor,
		})
		if err != nil {
			return err
		}
		next, err := q.NextTemplateVersion(ctx, key)
		if err != nil {
			return err
		}
		// Retire the old one inside the same transaction as inserting the new,
		// or a failure between them leaves a key with no active template and
		// every plank falling back to the embedded shape.
		if err := q.SupersedeTemplate(ctx, key); err != nil {
			return err
		}
		created, err = q.InsertTemplate(ctx, gen.InsertTemplateParams{
			ID: uuid.New(), TemplateKey: key, FileID: asset.ID,
			Version: next, UploadedBy: actor, Notes: notesPtr,
		})
		return err
	})
	if err != nil {
		obs.FromContext(ctx).Error("could not record a design template", "key", key, "error", err)
		detail(c, http.StatusInternalServerError, "Could not record the template.")
		return
	}

	obs.FromContext(ctx).Info("design template replaced",
		"key", key, "version", created.Version, "by", actor, "bytes", len(source))
	c.JSON(http.StatusCreated, templateResponse{
		Key: key, Version: created.Version, Filename: header.Filename,
		SizeBytes: int64(len(source)), UploadedBy: actor, Notes: notesPtr,
		CreatedAt: db.Time(created.CreatedAt), Source: "uploaded", Kind: "scad",
	})
}

// templateLoader reads an uploaded template for the renderer.
//
// Returns ok=false when nobody has replaced this key, which is the normal case
// and means "use the embedded copy". An error is only returned when a row says
// there IS an override and the object could not be fetched - see the note on
// personalise.TemplateLoader for why that must not fall back.
func (s *Server) templateLoader() func(context.Context, string) ([]byte, bool, error) {
	return func(ctx context.Context, key string) ([]byte, bool, error) {
		row, err := s.store.Q.GetActiveTemplate(ctx, key)
		if isNoRows(err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if s.storage == nil {
			return nil, false, fmt.Errorf("object storage is not configured")
		}
		// An uploaded version never changes (see template_source_cache.go).
		if source, ok := templateSources.get(row.StorageKey); ok {
			return source, true, nil
		}
		obj, err := s.storage.Get(ctx, row.StorageKey)
		if err != nil {
			return nil, false, err
		}
		defer func() { _ = obj.Body.Close() }()
		source, err := io.ReadAll(io.LimitReader(obj.Body, maxTemplateBytes+1))
		if err != nil {
			return nil, false, err
		}
		templateSources.put(row.StorageKey, source)
		return source, true, nil
	}
}
