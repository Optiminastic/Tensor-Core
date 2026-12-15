package httpapi

// Rendering a product the registry describes, rather than one Go knows about.
//
// Everything a render needs - which .scad, and which of the customer's answers
// feed which of its variables - has lived in Go: templateForHearts picks the
// file, ParamsFromProperties knows that "STEP 4-First Name-" means NAME_L, and
// generatedSKUSegments decides whether Tensor renders the product at all. That
// works for one family and puts a deploy in front of every product after it.
//
// This resolves the same three answers from the registry instead. A SKU finds
// a product, the product names a template and a field mapping, and the mapping
// becomes -D flags.
//
// It is deliberately ADDITIVE. A SKU the registry does not describe resolves
// nothing and the caller falls through to the path that has been printing
// planks all along, so configuring a new product cannot change an existing
// one. Retiring the hardcoded path is a later decision, taken once something
// real has printed through this one.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/personalise"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// renderPlan is everything one model generation needs, however it was decided.
//
// Both paths produce one of these, so renderColouredPlank and
// storeGeneratedModel no longer care which. That is the point: the alternative
// is those two growing a branch each, and a branch each is how the DNP path
// and its replacement drift apart while both look correct.
type renderPlan struct {
	// Template is the key the renderer resolves - an uploaded override where
	// there is one, the embedded .scad otherwise.
	Template string
	// Args are the -D flags, complete except for PART. PART changes between
	// the two passes over the same arguments, so the caller adds it.
	Args map[string]string
	// Label is the descriptive middle of the stored filename, so an operator
	// reading a file list can tell one model from another without opening it.
	Label string
	// Stored goes beside the file and is what "is this model still what the
	// order says?" is answered from later.
	Stored storedRenderParams
}

// argsForPart is Args with the piece selector set, for one of the two coloured
// passes.
//
// THE VARIABLE IS NOT ALWAYS "PART". personalise.PieceArg decides, because a
// template may name it something else - the charm file calls it export_part
// and its values plank_part/text_part. This used to hardcode PART, and a file
// that does not declare PART simply ignored it: export_part kept its default
// "all", both passes returned the whole plank, and the 3MF held two
// overlapping copies of the model in two colours. It sliced and it printed.
func (p renderPlan) argsForPart(part string) map[string]string {
	out := make(map[string]string, len(p.Args)+1)
	for k, v := range p.Args {
		out[k] = v
	}
	name, value := personalise.PieceArg(p.Template, part)
	out[name] = personalise.Quote(value)
	return out
}

// withLetteringColour gives a self-colouring template the customer's colour.
//
// Only the charm file wants this today, and only when the colour is one the
// file offers: an unrecognised name leaves the file's own default alone rather
// than failing the render, because nothing that PRINTS depends on this value -
// the 3MF takes its colour from the hex on each mesh.
//
// Returns a copy. Mutating Args in place would leak the first pass's value
// into the second, which is the bug argsForPart was already written to avoid.
func (p renderPlan) withLetteringColour(colour string) renderPlan {
	name := personalise.CharmColourName(colour)
	if name == "" || p.Args == nil || !personalise.WantsLetteringColour(p.Template) {
		return p
	}
	args := make(map[string]string, len(p.Args)+1)
	for k, v := range p.Args {
		args[k] = v
	}
	args["text_color"] = personalise.Quote(name)
	p.Args = args
	return p
}

// describe is the one-line summary written to the job's history, so a
// generated model and an uploaded one are distinguishable months later.
//
// The plank form is kept verbatim - "AMENA / SALMAN, 2 heart(s), dnp_two_heart"
// is what every existing history entry reads like, and changing it would make
// the same event look like two different ones either side of this change.
func (p renderPlan) describe() string {
	if len(p.Stored.Args) == 0 {
		return fmt.Sprintf("%s / %s, %d heart(s), %s",
			p.Stored.NameLeft, p.Stored.NameRight, p.Stored.Hearts, p.Template)
	}
	names := make([]string, 0, len(p.Stored.Args))
	for name := range p.Stored.Args {
		names = append(names, name)
	}
	// Sorted, so the same render reads the same way twice rather than naming
	// whichever field map iteration reached first.
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+p.Stored.Args[name])
	}
	return fmt.Sprintf("%s from %s: %s", p.Label, p.Template, strings.Join(parts, ", "))
}

// errNoRegistryPlan says the registry does not describe this SKU.
//
// Not a failure: most SKUs are not in the registry and the caller falls back.
// Named so the fallback is a deliberate branch rather than an err == nil test
// that would also swallow a real database error.
var errNoRegistryPlan = errors.New("no registry configuration for this SKU")

// resolveRenderPlan builds a plan from the registry, or reports that it cannot.
//
// Every "cannot" is errNoRegistryPlan wrapping the reason, EXCEPT a mapping
// that exists and does not fit the order - that is a real failure and must
// hold the job. The distinction matters: falling back when a product IS
// configured would render it through the plank path, which would either
// produce a plank-shaped model for a keychain or fail with a message about
// names the product does not have.
func (s *Server) resolveRenderPlan(
	ctx context.Context, job gen.ProductionJob, props []production.LineProp,
) (renderPlan, error) {
	// A job made from a whole-combo line before its items existed (SC-RED,
	// part "rose") rebuilds from the item's own product (3DRN), so it does
	// not depend on the combo's parts still being set up. See legacy_combo.go.
	if item, ok := s.legacyComboItemSKU(ctx, deref(job.Sku), partRoleOf(job)); ok {
		if roles := s.partRolesForSKU(ctx, item); len(roles) > 0 {
			job.Sku, job.PartRole = &item, roles[0]
		}
	}
	sku := strings.TrimSpace(deref(job.Sku))
	if sku == "" {
		return renderPlan{}, fmt.Errorf("%w: the job carries no SKU", errNoRegistryPlan)
	}

	product, err := s.store.Q.FindProductBySKU(ctx, sku)
	if isNoRows(err) {
		return renderPlan{}, fmt.Errorf("%w: %s", errNoRegistryPlan, sku)
	}
	if err != nil {
		// A database failure is not "this product is unconfigured". Falling
		// back here would render a configured product through the plank path
		// because the registry was briefly unreachable.
		return renderPlan{}, fmt.Errorf("look up %s in the registry: %w", sku, err)
	}

	role := partRoleOf(job)

	// THE VARIANT'S OWN FILE, falling back to the product's.
	//
	// templateKeyForRole, which this used to call, answers for the PRODUCT and
	// refuses outright when two variants name different keys. That was right
	// while every colourway of a product printed from one file. It is now the
	// thing that makes a file per child SKU impossible, and it fails the worst
	// way available: the product stops rendering and says only that it "names
	// no template", which is the same message as having uploaded nothing.
	// AND THE COLOURWAY THEY CHOSE, not the one on the order line. For a
	// product whose child SKUs are separate self-colouring files, the file is
	// the colour - so a customer who changed their mind on the link and had
	// the file resolved from the SKU they bought would be sent the colour
	// they rejected. See skuForColourway.
	fileSKU := s.skuForColourway(ctx, product.ID, sku, job)

	// A job made before its SKU was in the registry was filed under the
	// default part, "body". When the product prints ONE part under another
	// name (the Desk Name Plank's "desk plank"), that part is the job's: without
	// this the job can never rebuild, and falls through to the plank path with
	// "a plank needs both names". Two or more parts stay ambiguous and refuse.
	if role == designRoleBody {
		if _, ok := s.templateForVariant(ctx, product.ID, fileSKU, role); !ok {
			if roles := s.partRolesForRenderSKU(ctx, product.ID, fileSKU); len(roles) == 1 {
				role = roles[0]
			}
		}
	}

	template, ok := s.templateForVariant(ctx, product.ID, fileSKU, role)
	if !ok {
		// Half-configured: a product with a mapping and no template cannot
		// render, and a product with neither is simply not this system's yet.
		return renderPlan{}, fmt.Errorf(
			"%w: %s names no template for %s", errNoRegistryPlan, product.Code, role)
	}

	// This VARIANT's mapping, falling back to the product's - the same rule
	// that chose the file above, so a child SKU with its own drawing may name
	// the customer's text whatever that drawing calls it.
	rows := s.fieldMapsFor(ctx, product.ID, fileSKU, role)
	if len(rows) == 0 {
		return renderPlan{}, fmt.Errorf(
			"%w: %s maps no fields for %s", errNoRegistryPlan, product.Code, role)
	}
	maps := toFieldMaps(rows)

	// Past this point the product IS configured, so every failure is the
	// order's or the configuration's and none of them fall back.
	props = withVariantColour(props, maps, job, s.nonTextVariables(ctx, template))
	args, err := personalise.MappedArgs(props, maps)
	if err != nil {
		return renderPlan{}, err
	}

	obs.FromContext(ctx).Info("rendering from the registry",
		"job", job.JobNumber, "sku", sku, "product", product.Code,
		"part", role, "template", template, "fields", len(maps))

	return renderPlan{
		Template: template,
		Args:     args,
		Label:    product.Code,
		Stored: storedRenderParams{
			Template: template,
			// Which of the product's design files this model is. Without it,
			// a combo's three models all record the same product and a
			// "does this still match the order?" comparison could not tell
			// the rose's model from the keychain's.
			Role: role,
			// The mapped arguments themselves, because for a registry product
			// there is no NameLeft/Hearts to compare - the args ARE what the
			// model was built from, and they are what a later "does this still
			// match the order?" has to compare.
			Args: args,
		},
	}, nil
}

// rendersProduct reports whether Tensor builds this product's model itself.
//
// The registry first, then the hardcoded families. A product configured in the
// registry renders without anybody editing generatedSKUSegments and deploying
// - the cycle that ran twice in one day for PDNP, SC, SCWL and DNPWL - while
// every family printing today keeps working from the list it always used.
//
// Takes a context because the registry half needs the database. The pure
// IsGeneratedProduct stays, and stays the answer on the two paths that run
// per row of a list page, where a lookup each would be an N+1 for a column.
func (s *Server) rendersProduct(ctx context.Context, sku, productName string) bool {
	if IsGeneratedProduct(sku, productName) {
		return true
	}
	return s.registryRendersSKU(ctx, sku)
}

// registryRendersSKU reports whether the registry describes this SKU well
// enough to render it.
//
// The dispatch switch. IsGeneratedProduct consults it before its hardcoded
// segment list, which is what lets a product added through the registry render
// without anybody editing generatedSKUSegments and deploying - a cycle that
// ran twice in one day for PDNP, SC, SCWL and DNPWL.
//
// Cheap and fails CLOSED: an unreachable registry answers "no", and the
// hardcoded list still covers every product printing today. Answering "yes" on
// an error would route a live plank into a path that then could not find its
// configuration.
func (s *Server) registryRendersSKU(ctx context.Context, sku string) bool {
	sku = strings.TrimSpace(sku)
	if sku == "" {
		return false
	}
	product, err := s.store.Q.FindProductBySKU(ctx, sku)
	if err != nil {
		return false
	}
	roles := s.designRolesForProduct(ctx, product.ID)
	if len(roles) == 0 {
		return false
	}
	// ASKED PER ROLE, THROUGH THE SKU. fieldMapsFor resolves this SKU's own
	// mapping first and the product's second, so a product configured
	// entirely through per-SKU overrides answers yes - which one read of the
	// product's own rows cannot do, and answering no there means job creation
	// routes a paid order to the plank path and makes no job at all.
	//
	// One query per role, on a path walked once per order line. The N+1
	// warning below is about list pages, which ask this per row.
	for _, role := range roles {
		if len(s.fieldMapsFor(ctx, product.ID, sku, role)) > 0 {
			return true
		}
	}
	return false
}

// designRoleBody is the design file a product has when it has only one.
//
// Every product configured before combos existed is a body, and the column
// defaults to it, so "one file" is the zero case of "several" rather than a
// separate path.
const designRoleBody = "body"

// designRolePreview is the role of a file that is DRAWN AND NEVER PRINTED:
// the assembled product shown on the customer's personalisation link.
//
// Named rather than spelled out at each use because two things have to agree
// about it and disagreeing is a bed of scrap: this is the role whose template
// the preview renders from, and the role partRolesForRender refuses so that
// it can never become a production job.
const designRolePreview = "preview"

// partRoleOf is which of its product's design files this job prints.
func partRoleOf(job gen.ProductionJob) string {
	role := strings.TrimSpace(job.PartRole)
	if role == "" {
		return designRoleBody
	}
	return role
}

// withVariantColour answers a mapped COLOUR field the order did not send with
// the colour the customer bought.
//
// The storefront asks for the colour as a variant AND, on newer orders, as a
// field ("STEP 1 - Colour"). Older orders carry only the variant - "BLUE" on
// SC-BLU - so a product mapping the field refused them with "this order
// carries no step 1 colour" though the colour was on the line all along.
//
// Only a field whose key says colour, only when the order lacks it, and only
// when the line names one: the variant's first option, then the job's own
// colour column. A field the order did send is never touched.
//
// Never a variable the file declares as true/false or a number: "swap colors"
// says colour and is a flag, and a variant title written into it is a
// non-empty string, which OpenSCAD reads as TRUE - the Family Crossword Frame
// came out with its body and letters swapped. nonText holds those variables,
// lower-cased; nil means the file could not be read and nothing is excluded.
func withVariantColour(
	props []production.LineProp, maps []personalise.FieldMap, job gen.ProductionJob, nonText map[string]bool,
) []production.LineProp {
	have := make(map[string]bool, len(props))
	for _, p := range props {
		if strings.TrimSpace(p.Value) != "" {
			have[personalise.NormaliseKey(p.Name)] = true
		}
	}
	colour := colourFromVariant(job.VariantTitle)
	if colour == "" {
		colour = strings.TrimSpace(deref(job.Colour))
	}
	if colour == "" {
		return props
	}
	out := props
	for _, m := range maps {
		key := personalise.NormaliseKey(m.PropertyKey)
		if m.Fixed != "" || have[key] || !(strings.Contains(key, "colour") || strings.Contains(key, "color")) ||
			nonText[strings.ToLower(strings.TrimSpace(m.ScadVariable))] {
			continue
		}
		out = append(out[:len(out):len(out)], production.LineProp{Name: m.PropertyKey, Value: colour})
		have[key] = true
	}
	return out
}
