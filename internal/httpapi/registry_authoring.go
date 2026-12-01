package httpapi

// Writing the registry: option axes, their values, the variants those make, and
// which file prints each one.
//
// Read lives in registry.go; this is everything that changes it. Kept apart
// because the read path is one query fan-out and these are a dozen small
// mutations with their own ownership checks - a variant may only be built from
// ITS product's option values, and nothing in the URL proves that.

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

func (s *Server) registerRegistryAuthoring(r *gin.Engine) {
	g := r.Group("/registry")
	g.Use(s.guards.RequireUser())
	manage := s.guards.RequirePermission(auth.RegistryManage.Key())

	g.POST("/products/:code/options", manage, s.createProductOption)
	g.PATCH("/options/:id", manage, s.updateProductOption)
	g.DELETE("/options/:id", manage, s.deleteProductOption)

	g.POST("/options/:id/values", manage, s.createOptionValue)
	g.PATCH("/option-values/:id", manage, s.updateOptionValue)
	g.DELETE("/option-values/:id", manage, s.deleteOptionValue)

	g.POST("/products/:code/variants", manage, s.createVariant)
	g.PATCH("/variants/:id", manage, s.updateVariant)
	g.DELETE("/variants/:id", manage, s.deleteVariant)
	g.PUT("/variants/:id/design", manage, s.setVariantDesign)
	// Product-level, because that is the unit somebody thinks in: every colour
	// of a plank prints from the same .scad and differs by filament, which is
	// not geometry. Setting it twenty times, once per SKU, is the same answer
	// typed twenty times and nineteen chances to get one of them wrong.
	g.PUT("/products/:code/design", manage, s.setProductDesign)
}

// optionWriteRequest is one axis of choice: heart_count, light, colour.
type optionWriteRequest struct {
	Code     string `json:"code" binding:"required,max=32"`
	Label    string `json:"label" binding:"required,max=80"`
	Position int32  `json:"position"`
}

// optionValueWriteRequest is one allowed answer on an axis.
type optionValueWriteRequest struct {
	Code     string `json:"code" binding:"required,max=48"`
	Label    string `json:"label" binding:"required,max=80"`
	Position int32  `json:"position"`
}

// variantWriteRequest is one sellable combination.
//
// OptionValueIDs is the whole set, not a delta: a variant IS its option values,
// so a partial write would leave one that is "2 hearts" and nothing else. Empty
// is allowed - a product with no axes yet still has a variant to sell.
type variantWriteRequest struct {
	Name           string   `json:"name" binding:"required,max=200"`
	SKU            *string  `json:"sku"`
	Status         string   `json:"status" binding:"required,oneof=active retired"`
	OptionValueIDs []string `json:"option_value_ids"`
}

// variantDesignRequest names the file that prints one role of a variant.
//
// Exactly one of TemplateKey and DesignID, mirroring the CHECK on the table
// rather than trusting a caller: a row with both would mean two files print the
// same part, and a row with neither means nothing prints it at all.
//
// Role is free text, bounded only in length. It used to be oneof=body base,
// which was true when a product printed one thing and false the moment one
// printed three: the combo's parts are a plank, a rose and a keychain, named
// for what an operator picks up. The column never restricted it.
type variantDesignRequest struct {
	Role        string  `json:"role" binding:"required,max=24"`
	TemplateKey *string `json:"template_key"`
	DesignID    *string `json:"design_id"`
}

func trimmed(v string) string { return strings.TrimSpace(v) }

// productFromCode resolves the :code path segment, answering 404 itself.
func (s *Server) productFromCode(c *gin.Context) (gen.Product, bool) {
	product, err := s.store.Q.GetProductByCode(c.Request.Context(), trimmed(c.Param("code")))
	if isNoRows(err) {
		detail(c, http.StatusNotFound, "That product is not in the registry.")
		return gen.Product{}, false
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not load the product.")
		return gen.Product{}, false
	}
	return product, true
}

func (s *Server) createProductOption(c *gin.Context) {
	product, ok := s.productFromCode(c)
	if !ok {
		return
	}
	var req optionWriteRequest
	if !bindJSON(c, &req) {
		return
	}

	row, err := s.store.Q.InsertProductOption(c.Request.Context(), gen.InsertProductOptionParams{
		ID: uuid.New(), ProductID: product.ID,
		Code: trimmed(req.Code), Label: trimmed(req.Label), Position: req.Position,
	})
	if isUniqueViolation(err) {
		detail(c, http.StatusConflict, "This product already has an option with that code.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not add the option.")
		return
	}
	c.JSON(http.StatusCreated, productOptionResponse{
		ID: row.ID.String(), Code: row.Code, Label: row.Label,
		Values: []optionValueResponse{},
	})
}

func (s *Server) updateProductOption(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req optionWriteRequest
	if !bindJSON(c, &req) {
		return
	}

	row, err := s.store.Q.UpdateProductOption(c.Request.Context(), gen.UpdateProductOptionParams{
		ID: id, Code: trimmed(req.Code), Label: trimmed(req.Label), Position: req.Position,
	})
	if isNoRows(err) {
		detail(c, http.StatusNotFound, "That option does not exist.")
		return
	}
	if isUniqueViolation(err) {
		detail(c, http.StatusConflict, "This product already has an option with that code.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not update the option.")
		return
	}
	c.JSON(http.StatusOK, productOptionResponse{
		ID: row.ID.String(), Code: row.Code, Label: row.Label,
		Values: []optionValueResponse{},
	})
}

func (s *Server) deleteProductOption(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.store.Q.DeleteProductOption(c.Request.Context(), id); err != nil {
		detail(c, http.StatusInternalServerError, "Could not delete the option.")
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) createOptionValue(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req optionValueWriteRequest
	if !bindJSON(c, &req) {
		return
	}

	row, err := s.store.Q.InsertOptionValue(c.Request.Context(), gen.InsertOptionValueParams{
		ID: uuid.New(), OptionID: id,
		Code: trimmed(req.Code), Label: trimmed(req.Label), Position: req.Position,
	})
	if isUniqueViolation(err) {
		detail(c, http.StatusConflict, "That option already has a value with that code.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not add the value.")
		return
	}
	c.JSON(http.StatusCreated, optionValueResponse{
		ID: row.ID.String(), Code: row.Code, Label: row.Label,
	})
}

func (s *Server) updateOptionValue(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req optionValueWriteRequest
	if !bindJSON(c, &req) {
		return
	}

	row, err := s.store.Q.UpdateOptionValue(c.Request.Context(), gen.UpdateOptionValueParams{
		ID: id, Code: trimmed(req.Code), Label: trimmed(req.Label), Position: req.Position,
	})
	if isNoRows(err) {
		detail(c, http.StatusNotFound, "That option value does not exist.")
		return
	}
	if isUniqueViolation(err) {
		detail(c, http.StatusConflict, "That option already has a value with that code.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not update the value.")
		return
	}
	c.JSON(http.StatusOK, optionValueResponse{
		ID: row.ID.String(), Code: row.Code, Label: row.Label,
	})
}

func (s *Server) deleteOptionValue(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.store.Q.DeleteOptionValue(c.Request.Context(), id); err != nil {
		detail(c, http.StatusInternalServerError, "Could not delete the value.")
		return
	}
	c.Status(http.StatusNoContent)
}

// parseOwnedValueIDs checks every option value exists and belongs to product.
//
// The IDs arrive from a client that can send anything, and the tables give no
// direct link from a value to a product - only value -> option -> product. A
// variant built from another product's values would be a combination that
// cannot occur, and would render as one product wearing another's options.
func (s *Server) parseOwnedValueIDs(
	c *gin.Context, raw []string, productID uuid.UUID,
) ([]uuid.UUID, bool) {
	out := make([]uuid.UUID, 0, len(raw))
	for _, v := range raw {
		id, err := uuid.Parse(trimmed(v))
		if err != nil {
			detail(c, http.StatusBadRequest, "One of the option values is not a valid id.")
			return nil, false
		}
		owner, err := s.store.Q.GetOptionValueProduct(c.Request.Context(), id)
		if isNoRows(err) {
			detail(c, http.StatusBadRequest, "One of the option values does not exist.")
			return nil, false
		}
		if err != nil {
			detail(c, http.StatusInternalServerError, "Could not check the option values.")
			return nil, false
		}
		if owner != productID {
			detail(c, http.StatusBadRequest,
				"An option value belongs to a different product.")
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// normaliseSKU keeps a blank SKU as NULL rather than "".
//
// Nine live plank lines carry no SKU and are matched by product name; an empty
// string would collide with every other blank under the unique index and make
// the second of them unsaveable.
func normaliseSKU(sku *string) *string {
	if sku == nil {
		return nil
	}
	trimmedSKU := trimmed(*sku)
	if trimmedSKU == "" {
		return nil
	}
	return &trimmedSKU
}

func (s *Server) createVariant(c *gin.Context) {
	product, ok := s.productFromCode(c)
	if !ok {
		return
	}
	var req variantWriteRequest
	if !bindJSON(c, &req) {
		return
	}
	valueIDs, ok := s.parseOwnedValueIDs(c, req.OptionValueIDs, product.ID)
	if !ok {
		return
	}

	variantID := uuid.New()
	// One transaction: a variant that exists but carries none of its option
	// values is not a lesser version of the thing, it is a different and wrong
	// thing - it would match no order and show as a blank combination.
	err := s.store.InTx(c.Request.Context(), func(q *gen.Queries) error {
		if _, err := q.InsertVariant(c.Request.Context(), gen.InsertVariantParams{
			ID: variantID, ProductID: product.ID, Sku: normaliseSKU(req.SKU),
			Name: trimmed(req.Name), Status: req.Status,
		}); err != nil {
			return err
		}
		for _, valueID := range valueIDs {
			if err := q.AddVariantOptionValue(c.Request.Context(),
				gen.AddVariantOptionValueParams{VariantID: variantID, OptionValueID: valueID},
			); err != nil {
				return err
			}
		}
		return nil
	})
	if isUniqueViolation(err) {
		detail(c, http.StatusConflict, "Another variant already uses that SKU.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not create the variant.")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": variantID.String()})
}

func (s *Server) updateVariant(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	existing, err := s.store.Q.GetVariant(c.Request.Context(), id)
	if isNoRows(err) {
		detail(c, http.StatusNotFound, "That variant does not exist.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not load the variant.")
		return
	}

	var req variantWriteRequest
	if !bindJSON(c, &req) {
		return
	}
	valueIDs, ok := s.parseOwnedValueIDs(c, req.OptionValueIDs, existing.ProductID)
	if !ok {
		return
	}

	// Replace the option set whole, like a bill of materials: a variant edited
	// half-way would be two combinations at once.
	err = s.store.InTx(c.Request.Context(), func(q *gen.Queries) error {
		if _, err := q.UpdateVariant(c.Request.Context(), gen.UpdateVariantParams{
			ID: id, Sku: normaliseSKU(req.SKU),
			Name: trimmed(req.Name), Status: req.Status,
		}); err != nil {
			return err
		}
		if err := q.ClearVariantOptions(c.Request.Context(), id); err != nil {
			return err
		}
		for _, valueID := range valueIDs {
			if err := q.AddVariantOptionValue(c.Request.Context(),
				gen.AddVariantOptionValueParams{VariantID: id, OptionValueID: valueID},
			); err != nil {
				return err
			}
		}
		return nil
	})
	if isUniqueViolation(err) {
		detail(c, http.StatusConflict, "Another variant already uses that SKU.")
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not update the variant.")
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) deleteVariant(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.store.Q.DeleteVariant(c.Request.Context(), id); err != nil {
		detail(c, http.StatusInternalServerError, "Could not delete the variant.")
		return
	}
	c.Status(http.StatusNoContent)
}

// setVariantDesign names the file that prints one role of a variant.
//
// The previous active row is retired rather than deleted, so which file printed
// a given batch stays answerable after somebody changes it.
func (s *Server) setVariantDesign(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req variantDesignRequest
	if !bindJSON(c, &req) {
		return
	}

	key := normaliseSKU(req.TemplateKey)
	var designID *uuid.UUID
	if raw := normaliseSKU(req.DesignID); raw != nil {
		parsed, err := uuid.Parse(*raw)
		if err != nil {
			detail(c, http.StatusBadRequest, "That design id is not valid.")
			return
		}
		designID = &parsed
	}
	// NEITHER means nothing prints this role for this SKU - how one colourway
	// stops using a file so the file can be removed. BOTH is still refused:
	// two files printing one part is what the table's CHECK forbids.
	if key != nil && designID != nil {
		detail(c, http.StatusBadRequest,
			"Name either a template or an uploaded design, not both.")
		return
	}

	ctx := c.Request.Context()
	variant, err := s.store.Q.GetVariant(ctx, id)
	if isNoRows(err) {
		detail(c, http.StatusNotFound, "That variant does not exist.")
		return
	} else if err != nil {
		detail(c, http.StatusInternalServerError, "Could not load the variant.")
		return
	}

	// THE CHECKS ITS SIBLING HAS ALWAYS HAD. putPreviewDesign refuses an
	// unknown key, a mapping the file cannot read, and pieces it does not
	// draw; this route refused none of them, so a SKU could be pointed at a
	// typo and find out at render time - on a customer's order, hours later.
	//
	// Only on the template branch: a design id names an uploaded 3MF, which
	// has no variables and no pieces to check.
	if key != nil {
		if refusal := s.variantDesignRefusal(ctx, variant, *key, req.Role); refusal != "" {
			detail(c, http.StatusUnprocessableEntity, refusal)
			return
		}
	}

	err = s.store.InTx(ctx, func(q *gen.Queries) error {
		if err := q.SupersedeVariantDesign(c.Request.Context(),
			gen.SupersedeVariantDesignParams{VariantID: id, Role: req.Role},
		); err != nil {
			return err
		}
		if key == nil && designID == nil {
			// NOTHING PRINTS THIS ROLE FOR THIS SKU now. No replacement row:
			// an active design naming no file is a state the table's own
			// CHECK forbids, and "no row" is already how every reader treats
			// an unconfigured SKU.
			return nil
		}
		_, err := q.InsertVariantDesign(c.Request.Context(), gen.InsertVariantDesignParams{
			ID: uuid.New(), VariantID: id, Role: req.Role,
			TemplateKey: key, DesignID: designID, Version: 1, Status: "active",
		})
		return err
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not set the design.")
		return
	}
	c.Status(http.StatusNoContent)
}

// variantDesignRefusal is why this SKU cannot print its role from this file,
// or "" when it can.
//
// Ordered so each check can rely on the one before it: a mapping cannot be
// checked against a file that does not exist, and pieces cannot be checked
// against a file whose variables are wrong.
//
// Every check here is BEST-EFFORT in the same way the rest of the registry is:
// a missing mapping, a file not uploaded yet, or an unreadable source all
// allow the save. Configuring in either order is normal, and the readiness
// panel is what reports a half-finished product - refusing here would force
// one order of operations on somebody setting a product up.
func (s *Server) variantDesignRefusal(
	ctx context.Context, variant gen.ProductVariant, key, role string,
) string {
	// 1. A FILE THAT EXISTS. The same sentence putPreviewDesign uses, because
	//    it is the same mistake on a different screen.
	if !s.templateExists(ctx, key) {
		return "There is no design file called " + key +
			". Upload it on the Designs tab first."
	}
	// A ready model prints as it is: no variables to read, no pieces to draw.
	if s.isReadyModelTemplate(ctx, key) {
		return ""
	}

	sku := strings.TrimSpace(deref(variant.Sku))

	// 2. A FILE THAT READS WHAT THIS SKU SENDS IT. OpenSCAD accepts an
	//    unknown -D and never reads it, so a mapping pointing at a variable
	//    this file does not declare renders a model missing exactly what the
	//    customer asked for, and exits 0.
	if maps := s.fieldMapsFor(ctx, variant.ProductID, sku, role); len(maps) > 0 {
		if missing := s.undeclaredVariables(ctx, key, maps); len(missing) > 0 {
			return undeclaredVariablesDetail(key, missing)
		}
	}

	// 3. A FILE THAT DRAWS THE PIECES SOMEBODY CONFIGURED. Swapping the file
	//    after the scheme was written otherwise checks nothing, and a file
	//    that does not branch on those names renders an empty piece on every
	//    order - which slices, prints, and is scrap.
	//
	//    Skipped for a file that states its own colours: it has no configured
	//    pieces by construction, and its own are read from it.
	if parts := s.selfColouredParts(ctx, key); len(parts) > 0 {
		return ""
	}
	if parts := s.colourPartsForSKU(ctx, variant.ProductID, sku, role); len(parts) > 0 {
		return s.verifyPartsRenderFrom(ctx, key, parts)
	}
	return ""
}

// productDesignRequest names the file that prints a whole product.
//
// No DesignID counterpart to setVariantDesign's: an uploaded 3MF is one
// specific model and cannot print twenty colours, so applying one across a
// product would be wrong by construction. A template can, and does.
// Role is free text, bounded only in length - see variantDesignRequest. A
// combo's parts are named for what an operator picks up, and oneof=body base
// refused the first one anybody tried to add: "rose".
type productDesignRequest struct {
	Role string `json:"role" binding:"required,max=24"`
	// Empty means NOTHING PRINTS THIS ROLE, which is a real state rather than
	// a missing answer: it is what every freshly imported product already is.
	//
	// It was required, and that made the delete dialog a dead end - removing a
	// design file is refused while anything renders from it, and nothing could
	// be made to stop rendering from it short of deleting the product.
	TemplateKey string `json:"template_key" binding:"max=64"`
}

// setProductDesign points every variant of a product at one template.
//
// The registry stores designs per variant and always will - a variant is what
// a job resolves to. But nobody chooses per variant: the .scad is the product's,
// and templateKeyForProduct reads the rows back as one key. So this writes the
// same answer to each row rather than adding a second place a template can live
// and a second thing that can disagree with the first.
//
// Retired variants are included deliberately. A retired SKU still has jobs
// against it, and leaving its design pointing at the old key would make a
// re-render of one of those jobs print from a file nothing else uses any more.
func (s *Server) setProductDesign(c *gin.Context) {
	product, ok := s.productFromCode(c)
	if !ok {
		return
	}
	var req productDesignRequest
	if !bindJSON(c, &req) {
		return
	}
	key := strings.TrimSpace(req.TemplateKey)
	ctx := c.Request.Context()
	variants, err := s.store.Q.ListVariantsForProduct(ctx, product.ID)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the product's variants.")
		return
	}
	if len(variants) == 0 {
		// Nothing to attach it to, and a template attached to nothing renders
		// nothing. Said here rather than returning 204 over an empty loop,
		// which would look like it worked.
		detail(c, http.StatusUnprocessableEntity,
			"This product has no variants yet, so there is nothing to print from a template. "+
				"Import it from Shopify first.")
		return
	}

	// Checked once for the whole product: every variant is about to be pointed
	// at the same file.
	if key != "" && !s.templateExists(ctx, key) {
		detail(c, http.StatusUnprocessableEntity,
			"There is no design file called "+key+". Upload it on the Designs tab first.")
		return
	}

	err = s.store.InTx(ctx, func(q *gen.Queries) error {
		for _, v := range variants {
			// Superseded either way, so the row that printed past orders stays
			// readable - the reason these are retired rather than deleted.
			if err := q.SupersedeVariantDesign(ctx, gen.SupersedeVariantDesignParams{
				VariantID: v.ID, Role: req.Role,
			}); err != nil {
				return err
			}
			if key == "" {
				// NOTHING PRINTS IT NOW. No replacement row: an active design
				// naming no file is a state the table's own CHECK forbids,
				// and "no row" is already how an unconfigured product reads.
				continue
			}
			if _, err := q.InsertVariantDesign(ctx, gen.InsertVariantDesignParams{
				ID: uuid.New(), VariantID: v.ID, Role: req.Role,
				TemplateKey: &key, Version: 1, Status: "active",
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not set the design.")
		return
	}
	c.Status(http.StatusNoContent)
}
