package httpapi

// Product Creation from values typed in, instead of read from an order.
//
// Every registry product already says which fields its .scad takes - the
// Soulmate plank maps "step 2 first name", "step 3 second name" and "step 1
// colour" to name1, name2 and text_color - so the page asks for exactly
// those, and nothing is restated here. What is typed becomes one order line
// (the SKU plus a property per field), and that line goes through the very
// path an order's line does: resolveRenderPlan to check it, renderComboPart
// on the worker to make it. A file made this way and one made from an order
// with the same values are the same file.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/personalise"
	"github.com/Optiminastic/tensor-core/internal/production"
)

const (
	// manualProduct is the build product of a file made from typed values.
	manualProduct = "manual"
	// manualOrderNumber stands where a build's order number goes.
	manualOrderNumber = "MANUAL"
	// maxManualValue bounds one typed value; the longest real field (a
	// family's six names) is far below it.
	maxManualValue = 500
	maxManualCount = 40
)

func (s *Server) registerProductCreationManual(g *gin.RouterGroup, read gin.HandlerFunc) {
	g.GET("/manual/products", read, s.manualProducts)
	g.GET("/manual/fields", read, s.manualFields)
	g.POST("/manual/builds", read, s.startManualBuild)
}

type manualVariantDTO struct {
	SKU  string `json:"sku"`
	Name string `json:"name"`
}

type manualProductDTO struct {
	Code     string             `json:"code"`
	Name     string             `json:"name"`
	Variants []manualVariantDTO `json:"variants"`
}

// manualProducts answers GET .../manual/products: every registry product
// with a field mapping, and the SKUs it can be made as.
func (s *Server) manualProducts(c *gin.Context) {
	rows, err := s.store.Q.ListManualBuildVariants(c.Request.Context())
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the registry's products.")
		return
	}
	out := []manualProductDTO{}
	index := map[string]int{}
	for _, r := range rows {
		// Only a SKU that has a printable part: a product mapped for its
		// preview alone is drawn, never printed.
		if len(s.partRolesForSKU(c.Request.Context(), r.Sku)) == 0 {
			continue
		}
		i, ok := index[r.ProductCode]
		if !ok {
			i = len(out)
			index[r.ProductCode] = i
			out = append(out, manualProductDTO{Code: r.ProductCode, Name: r.ProductName, Variants: []manualVariantDTO{}})
		}
		out[i].Variants = append(out[i].Variants, manualVariantDTO{SKU: r.Sku, Name: r.VariantName})
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

type manualFieldDTO struct {
	// Key is the order field it stands for, and the key its value is sent
	// back under.
	Key       string   `json:"key"`
	Variable  string   `json:"variable"`
	ValueType string   `json:"value_type"`
	Required  bool     `json:"required"`
	Default   string   `json:"default"`
	MaxRunes  *int32   `json:"max_runes"`
	Parts     []string `json:"parts"`
	// Options, when set, are the only values this field takes, shown as one
	// choice instead of a text box.
	Options []manualOptionDTO `json:"options,omitempty"`
}

type manualOptionDTO struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// manualFieldsFor is every field this SKU's printed parts take, once each,
// in the registry's order. A fixed field is the configuration's, not the
// operator's, and is left out.
func (s *Server) manualFieldsFor(c *gin.Context, sku string) (gen.Product, []manualFieldDTO, bool) {
	product, fields, status, problem := s.manualFieldsCtx(c.Request.Context(), sku)
	if problem != "" {
		detail(c, status, problem)
		return gen.Product{}, nil, false
	}
	return product, fields, true
}

// manualFieldsCtx is manualFieldsFor without a request: a non-empty problem
// is the sentence to answer with, at status.
func (s *Server) manualFieldsCtx(ctx context.Context, sku string) (gen.Product, []manualFieldDTO, int, string) {
	product, err := s.store.Q.FindProductBySKU(ctx, sku)
	if err != nil {
		return gen.Product{}, nil, http.StatusNotFound, fmt.Sprintf("The registry has no active product with SKU %s.", sku)
	}
	roles := s.partRolesForSKU(ctx, sku)
	if len(roles) == 0 {
		return gen.Product{}, nil, http.StatusUnprocessableEntity, fmt.Sprintf("%s has no field mapping to fill in.", product.Code)
	}
	var fields []manualFieldDTO
	seen := map[string]int{}
	for _, role := range roles {
		for _, m := range s.fieldMapsFor(ctx, product.ID, sku, role) {
			if strings.TrimSpace(deref(m.FixedValue)) != "" {
				continue
			}
			key := personalise.NormaliseKey(m.PropertyKey)
			if i, ok := seen[key]; ok {
				// One answer feeds every part that reads it (the combo's
				// colour), and it is required if any part needs it.
				fields[i].Required = fields[i].Required || m.Required
				fields[i].Parts = append(fields[i].Parts, role)
				continue
			}
			seen[key] = len(fields)
			fields = append(fields, manualFieldDTO{
				Key: m.PropertyKey, Variable: m.ScadVariable, ValueType: m.ValueType,
				Required: m.Required, Default: deref(m.DefaultValue), MaxRunes: m.MaxRunes,
				Parts: []string{role},
			})
		}
	}
	plankHeartChoice(sku, fields)
	return product, fields, http.StatusOK, ""
}

// manualFields answers GET .../manual/fields?sku=: the inputs to show.
func (s *Server) manualFields(c *gin.Context) {
	sku := strings.TrimSpace(c.Query("sku"))
	if sku == "" {
		detail(c, http.StatusUnprocessableEntity, "Choose the product's SKU.")
		return
	}
	product, fields, ok := s.manualFieldsFor(c, sku)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"product_code": product.Code, "sku": sku, "fields": fields})
}

type manualBuildRequest struct {
	SKU    string            `json:"sku"`
	Values map[string]string `json:"values"`
}

// startManualBuild answers POST .../manual/builds: checks the typed values
// against the registry now, so a missing name is said on the page rather
// than after a trip to the worker, then queues the build.
func (s *Server) startManualBuild(c *gin.Context) {
	var req manualBuildRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		detail(c, http.StatusUnprocessableEntity, "Send the SKU and the values.")
		return
	}
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	sku := strings.TrimSpace(req.SKU)
	if sku == "" {
		detail(c, http.StatusUnprocessableEntity, "Choose the product's SKU.")
		return
	}
	if len(req.Values) > maxManualCount {
		detail(c, http.StatusUnprocessableEntity, "Too many values.")
		return
	}
	_, fields, ok := s.manualFieldsFor(c, sku)
	if !ok {
		return
	}
	line, problem := s.manualLine(c.Request.Context(), sku, fields, req.Values)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return
	}
	raw, err := json.Marshal([]production.LineItem{line})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not record the values.")
		return
	}
	s.startManual(c, slug, manualVariant(sku, line.Properties), raw)
}

// manualLine is the typed values as an order line, checked the way the
// worker will read it.
func (s *Server) manualLine(
	ctx context.Context, sku string, fields []manualFieldDTO, values map[string]string,
) (production.LineItem, string) {
	props, problem := manualProps(fields, values)
	if problem != "" {
		return production.LineItem{}, problem
	}
	if len(props) == 0 {
		return production.LineItem{}, "Fill in at least one value."
	}
	skuCopy := sku
	line := production.LineItem{SKU: &skuCopy, Quantity: 1, Properties: props}
	if v, err := s.store.Q.FindVariantBySKU(ctx, sku); err == nil && strings.TrimSpace(v.Name) != "" {
		name := v.Name
		line.VariantTitle = &name
	}
	return line, s.lineRenders(ctx, line)
}

// manualProps is the typed values as the order line properties the fields
// read, each checked against its field's limit or choices.
func manualProps(fields []manualFieldDTO, values map[string]string) ([]production.LineProp, string) {
	byKey := map[string]string{}
	for k, v := range values {
		byKey[personalise.NormaliseKey(k)] = strings.TrimSpace(v)
	}
	var props []production.LineProp
	for _, f := range fields {
		v := byKey[personalise.NormaliseKey(f.Key)]
		if len(f.Options) > 0 {
			prop, problem := chosenOption(f, v)
			if problem != "" {
				return nil, problem
			}
			props = append(props, prop)
			continue
		}
		if len([]rune(v)) > maxManualValue {
			return nil, fmt.Sprintf("%s is too long.", f.Key)
		}
		if f.MaxRunes != nil && *f.MaxRunes > 0 && len([]rune(v)) > int(*f.MaxRunes) {
			return nil, fmt.Sprintf("%s takes at most %d characters.", f.Key, *f.MaxRunes)
		}
		if v != "" {
			props = append(props, production.LineProp{Name: f.Key, Value: v})
		}
	}
	return props, ""
}

// lineRenders makes the same check the worker makes before it renders, per
// part, and says what stops the line, or "".
func (s *Server) lineRenders(ctx context.Context, line production.LineItem) string {
	sku := deref(line.SKU)
	for _, role := range s.partRolesForSKU(ctx, sku) {
		skuCopy := sku
		job := gen.ProductionJob{
			JobNumber: manualOrderNumber, Sku: &skuCopy, PartRole: role,
			VariantTitle: line.VariantTitle, PersonalisationProperties: propertiesJSON(line.Properties),
			Colours: []byte("[]"),
		}
		if _, err := s.planForLine(ctx, job, line.Properties); err != nil {
			if errors.Is(err, errNoRegistryPlan) {
				return fmt.Sprintf("The registry cannot make %s yet: %v.", sku, err)
			}
			return err.Error()
		}
	}
	return ""
}

// manualVariant identifies a manual build by what it is made from, so the
// same values typed twice download the first file.
func manualVariant(sku string, props []production.LineProp) string {
	sorted := append([]production.LineProp(nil), props...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	h := sha256.New()
	fmt.Fprintf(h, "%s|", strings.ToUpper(sku))
	for _, p := range sorted {
		fmt.Fprintf(h, "%s=%s;", p.Name, p.Value)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// startManual records and queues a manual build, or answers with the same
// one already made or on its way.
func (s *Server) startManual(c *gin.Context, brand, variant string, line []byte) {
	b, status, problem := s.queueManualBuild(c.Request.Context(), manualBuildArgs{
		brand: brand, orderNumber: manualOrderNumber, variant: variant, line: line,
		requestedBy: currentUserID(c),
	})
	if problem != "" {
		detail(c, status, problem)
		return
	}
	c.JSON(status, buildDTO(b))
}

// manualBuildArgs is one build made from a stored line rather than an
// order's own: typed values (order number MANUAL), or an order's line with
// some values changed (the order's own number, so the file is named for it).
type manualBuildArgs struct {
	brand       string
	orderNumber string
	variant     string
	line        []byte
	requestedBy string
	// product is the builder to use; empty is a registry product (manualProduct).
	product string
}

// queueManualBuild records and queues it, or returns the same build already
// made or on its way (200) instead of a new one (202).
func (s *Server) queueManualBuild(ctx context.Context, a manualBuildArgs) (gen.ProductCreationBuild, int, string) {
	product := a.product
	if product == "" {
		product = manualProduct
	}
	if s.productBuilds == nil || s.storage == nil {
		return gen.ProductCreationBuild{}, http.StatusConflict, "Background builds are not configured on this service."
	}
	if b, err := s.store.Q.FindReusableProductCreationBuild(ctx, gen.FindReusableProductCreationBuildParams{
		BrandSlug: a.brand, Product: product, Variant: a.variant, OrderNumber: a.orderNumber,
	}); err == nil {
		return b, http.StatusOK, ""
	}
	b, err := s.store.Q.InsertManualProductCreationBuild(ctx, gen.InsertManualProductCreationBuildParams{
		ID: uuid.New(), BrandSlug: a.brand, OrderNumber: a.orderNumber, Product: product,
		Variant: a.variant, RequestedBy: a.requestedBy, ManualLine: a.line,
	})
	if err != nil {
		return gen.ProductCreationBuild{}, http.StatusInternalServerError, "Could not record the build."
	}
	if err := s.productBuilds.Enqueue(ctx, b.ID); err != nil {
		msg := "Could not queue the build."
		_ = s.store.Q.MarkProductCreationBuild(ctx, gen.MarkProductCreationBuildParams{ID: b.ID, Status: "failed", Error: &msg})
		return gen.ProductCreationBuild{}, http.StatusInternalServerError, msg
	}
	return b, http.StatusAccepted, ""
}

// manualOrder is the order a manual build renders: none was placed, so it
// is the stored line under the MANUAL number.
func manualOrder(b gen.ProductCreationBuild) gen.Order {
	brand := b.BrandSlug
	return gen.Order{OrderNumber: b.OrderNumber, BrandSlug: &brand, LineItems: b.ManualLine}
}

// charmChoice is the heart choice's value for "a charm instead of hearts".
const charmChoice = "charm"

// plankHeartChoice turns a Dual Name Plank's heart count into one choice:
// 0 hearts, 1 heart (right-hand end), 2 hearts (both ends) or a charm (the
// peg pair at the right-hand end, no hearts). A charm is not a number of
// hearts - it is a different file (dnp_charm_joinery) - so it cannot be typed
// into the count, and the plank is offered exactly as the storefront sells it.
func plankHeartChoice(sku string, fields []manualFieldDTO) {
	if production.ProductFamily(sku, "") != "DNP" {
		return
	}
	for i, f := range fields {
		if f.Variable != "side_hearts" {
			continue
		}
		fields[i].Required = true
		fields[i].Default = "0"
		fields[i].Options = []manualOptionDTO{
			{Value: "0", Label: "0 hearts"},
			{Value: "1", Label: "1 heart"},
			{Value: "2", Label: "2 hearts"},
			{Value: charmChoice, Label: "Charm"},
		}
	}
}

// chosenOption is a choice field's answer as the order line property an
// order would carry: a heart count under the field's own name, or, for the
// charm, the storefront's "Charm" property that sends the line to the
// charm file.
func chosenOption(f manualFieldDTO, value string) (production.LineProp, string) {
	if value == "" {
		value = f.Default
	}
	for _, o := range f.Options {
		if !strings.EqualFold(o.Value, value) {
			continue
		}
		if o.Value == charmChoice {
			return production.LineProp{Name: "Charm", Value: "Charm"}, ""
		}
		return production.LineProp{Name: f.Key, Value: o.Value}, ""
	}
	return production.LineProp{}, fmt.Sprintf("Choose one of the options for %s.", f.Key)
}
