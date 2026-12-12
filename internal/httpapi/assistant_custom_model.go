package httpapi

// Custom 3MF files from the assistant: any registry product with its own
// values, either typed from nothing (a SKU and the fields) or as an order's
// item with some values changed ("116597, but ARKIT and KUMAR"). Both become
// one order line and go through the checks Product Creation's typed-values
// build makes (manualProps, lineRenders), so the assistant can only propose
// what the registry can make. Nothing is built until the person presses
// Generate 3MF (assistant_actions.go), which works the line out again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/personalise"
	"github.com/Optiminastic/tensor-core/internal/production"
)

const (
	customModelFileTool = "prepare_custom_model_file"
	modelFieldsTool     = "model_fields"
)

func (s *Server) customModelTools(brand string) []assistant.Tool {
	return []assistant.Tool{
		{
			Name: modelFieldsTool,
			Description: "The fields a registry product's model takes for one SKU (names, colours, heart " +
				"choice...), each with its key, whether it is required, its default, its character limit " +
				"and its allowed choices. Call it before prepare_custom_model_file when values are typed " +
				"without an order, to use the exact field keys.",
			Permission: auth.ProductionRead.Key(),
			Properties: map[string]any{"sku": stringProp("The variant's SKU, e.g. DNP-RED")},
			Required:   []string{"sku"},
			Run:        s.assistantModelFields,
		},
		{
			Name: customModelFileTool,
			Description: "Prepare a 3MF with custom values for any registry product. With an order: that " +
				"order's item, keeping its values except the ones given (use this when someone says " +
				"'order X but with these names/colours'). Without an order: a SKU and every value typed. " +
				"Values are keyed by the field key (from model_fields or the order's item) or the model " +
				"variable. Like prepare_model_file it builds nothing: it checks the values and shows a " +
				"Generate 3MF button. When it says a value is wrong or missing, ask the person.",
			Permission: auth.ProductionRead.Key(),
			Properties: map[string]any{
				"order": stringProp("Optional order number; empty to type every value"),
				"sku":   stringProp("The SKU to make; with an order, picks which item when it has several"),
				"item":  intProp("With an order, which matching item (1 = first) when the same SKU appears more than once"),
				"values": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"},
					"description": "Field key or model variable -> value, e.g. {\"name 1\": \"ARKIT\", \"first colour\": \"RED\"}"},
				"brand": stringProp("Without an order: brand slug; empty for the conversation's brand"),
			},
			Run: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return s.assistantPrepareCustomModel(ctx, raw, brand)
			},
		},
	}
}

func (s *Server) assistantModelFields(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[struct {
		SKU string `json:"sku"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sku, err := requireQuery(in.SKU)
	if err != nil {
		return nil, err
	}
	product, fields, _, problem := s.manualFieldsCtx(ctx, sku)
	if problem != "" {
		return nil, errors.New(problem)
	}
	return map[string]any{"product_code": product.Code, "product": product.Name, "sku": sku, "fields": fields}, nil
}

// customModelRequest is what prepare_custom_model_file takes, and what the
// confirm step replays.
type customModelRequest struct {
	Order  string            `json:"order"`
	SKU    string            `json:"sku"`
	Item   int               `json:"item"`
	Values map[string]string `json:"values"`
	Brand  string            `json:"brand"`
}

// customBuild is the line a custom build renders and where it came from.
type customBuild struct {
	line        production.LineItem
	orderNumber string
	brand       string
	values      map[string]string
	changed     []string
}

func (s *Server) assistantPrepareCustomModel(ctx context.Context, raw json.RawMessage, brand string) (any, error) {
	in, err := decodeInput[customModelRequest](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Brand) == "" {
		in.Brand = brand
	}
	b, problem := s.customLine(ctx, in)
	if problem != "" {
		return map[string]any{"can_build": false, "reason": problem}, nil
	}
	sku := deref(b.line.SKU)
	return map[string]any{
		"can_build": true, "needs_confirmation": true, "custom": true,
		"order_number": b.orderNumber, "brand": b.brand, "sku": sku, "item": in.Item,
		"values": b.values, "changed": b.changed,
		"items": []map[string]string{{"name": deref(b.line.VariantTitle), "sku": sku}},
		"note":  "Nothing is built yet. The person presses Generate 3MF under this step to start it.",
	}, nil
}

// customLine works out the line to build, or says why it cannot.
func (s *Server) customLine(ctx context.Context, in customModelRequest) (customBuild, string) {
	if len(in.Values) > maxManualCount {
		return customBuild{}, "Too many values."
	}
	if strings.TrimSpace(in.Order) != "" {
		return s.customOrderLine(ctx, in)
	}
	sku := strings.TrimSpace(in.SKU)
	if sku == "" {
		return customBuild{}, "Say the SKU to make, or the order to start from."
	}
	brand := strings.TrimSpace(in.Brand)
	if ok, err := s.store.Q.BrandExists(ctx, brand); err != nil || !ok {
		return customBuild{}, fmt.Sprintf("There is no brand %q to build under; say which brand.", brand)
	}
	_, fields, _, problem := s.manualFieldsCtx(ctx, sku)
	if problem != "" {
		return customBuild{}, problem
	}
	values, problem := fieldValues(fields, in.Values)
	if problem != "" {
		return customBuild{}, problem
	}
	line, problem := s.manualLine(ctx, sku, fields, values)
	if problem != "" {
		return customBuild{}, problem
	}
	return customBuild{line: line, orderNumber: manualOrderNumber, brand: brand,
		values: lineValues(fields, line), changed: changedKeys(values)}, ""
}

// customOrderLine is an order's item with the given values changed.
func (s *Server) customOrderLine(ctx context.Context, in customModelRequest) (customBuild, string) {
	order, err := s.assistantOneOrder(ctx, strings.TrimSpace(in.Order))
	if err != nil {
		return customBuild{}, err.Error()
	}
	li, problem := s.pickOrderLine(ctx, order.OrderNumber, order.LineItems, in)
	if problem != "" {
		return customBuild{}, problem
	}
	sku := deref(li.SKU)
	_, fields, _, problem := s.manualFieldsCtx(ctx, sku)
	if problem != "" {
		return customBuild{}, problem
	}
	changes, problem := fieldValues(fields, in.Values)
	if problem != "" {
		return customBuild{}, problem
	}
	merged := lineValues(fields, li)
	for k, v := range changes {
		merged[k] = v
	}
	props, problem := manualProps(fields, merged)
	if problem != "" {
		return customBuild{}, problem
	}
	li.Properties = append(props, otherProps(fields, li.Properties)...)
	li.Quantity = 1
	if problem := s.lineRenders(ctx, li); problem != "" {
		return customBuild{}, problem
	}
	return customBuild{line: li, orderNumber: order.OrderNumber, brand: deref(order.BrandSlug),
		values: lineValues(fields, li), changed: changedKeys(changes)}, ""
}

// pickOrderLine finds the order item to change: the registry items, narrowed
// by SKU, then by position when the same SKU appears more than once.
func (s *Server) pickOrderLine(
	ctx context.Context, number string, raw []byte, in customModelRequest,
) (production.LineItem, string) {
	var lines []production.LineItem
	if err := jsonUnmarshalLines(raw, &lines); err != nil {
		return production.LineItem{}, "This order's line items could not be read."
	}
	var match []production.LineItem
	for _, li := range lines {
		li = s.resolveLineSKU(ctx, li)
		sku := strings.TrimSpace(deref(li.SKU))
		if sku == "" || len(s.partRolesForSKU(ctx, sku)) == 0 {
			continue
		}
		if in.SKU == "" || strings.EqualFold(sku, strings.TrimSpace(in.SKU)) {
			match = append(match, li)
		}
	}
	switch {
	case len(match) == 0:
		return production.LineItem{}, fmt.Sprintf("Order %s has no registry item%s.", number, skuSuffix(in.SKU))
	case in.Item > 0 && in.Item <= len(match):
		return match[in.Item-1], ""
	case len(match) == 1:
		return match[0], ""
	}
	var list []string
	for i, li := range match {
		list = append(list, fmt.Sprintf("%d: %s %s (%s)", i+1, deref(li.SKU), deref(li.VariantTitle), propsText(li.Properties)))
	}
	return production.LineItem{}, fmt.Sprintf("Order %s has %d items that could be meant - give the sku and item number: %s",
		number, len(match), strings.Join(list, "; "))
}

func skuSuffix(sku string) string {
	if strings.TrimSpace(sku) == "" {
		return ""
	}
	return " with SKU " + strings.TrimSpace(sku)
}

func propsText(props []production.LineProp) string {
	var parts []string
	for _, p := range props {
		if !strings.HasPrefix(p.Name, "_") {
			parts = append(parts, p.Name+": "+p.Value)
		}
	}
	return strings.Join(parts, ", ")
}

// fieldValues maps the given values onto the fields' own keys, accepting a
// field's key or its model variable, and refuses a key no field has.
func fieldValues(fields []manualFieldDTO, given map[string]string) (map[string]string, string) {
	byName := map[string]string{}
	var known []string
	for _, f := range fields {
		byName[personalise.NormaliseKey(f.Key)] = f.Key
		byName[personalise.NormaliseKey(f.Variable)] = f.Key
		known = append(known, f.Key)
	}
	out := map[string]string{}
	for k, v := range given {
		key, ok := byName[personalise.NormaliseKey(k)]
		if !ok {
			return nil, fmt.Sprintf("This product has no field %q. Its fields are: %s.", k, strings.Join(known, ", "))
		}
		out[key] = strings.TrimSpace(v)
	}
	return out, ""
}

// lineValues reads each field's value off a line, a charm included.
func lineValues(fields []manualFieldDTO, li production.LineItem) map[string]string {
	out := map[string]string{}
	for _, f := range fields {
		for _, p := range li.Properties {
			if personalise.NormaliseKey(p.Name) == personalise.NormaliseKey(f.Key) && strings.TrimSpace(p.Value) != "" {
				out[f.Key] = strings.TrimSpace(p.Value)
			}
			if len(f.Options) > 0 && strings.EqualFold(p.Name, "charm") && strings.TrimSpace(p.Value) != "" {
				out[f.Key] = charmChoice
			}
		}
	}
	return out
}

// otherProps keeps a line's properties no field reads, except the charm
// marker, which the heart choice now decides.
func otherProps(fields []manualFieldDTO, props []production.LineProp) []production.LineProp {
	keys := map[string]bool{"charm": true}
	for _, f := range fields {
		keys[personalise.NormaliseKey(f.Key)] = true
	}
	var out []production.LineProp
	for _, p := range props {
		if !keys[personalise.NormaliseKey(p.Name)] {
			out = append(out, p)
		}
	}
	return out
}

func changedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// startCustomBuild queues a confirmed custom build, the line worked out
// again from what was proposed.
func (s *Server) startCustomBuild(ctx context.Context, in customModelRequest, userID string) (customStart, int, string) {
	b, problem := s.customLine(ctx, in)
	if problem != "" {
		return customStart{}, http.StatusUnprocessableEntity, problem
	}
	raw, err := json.Marshal([]production.LineItem{b.line})
	if err != nil {
		return customStart{}, http.StatusInternalServerError, "Could not record the values."
	}
	build, status, problem := s.queueManualBuild(ctx, manualBuildArgs{
		brand: b.brand, orderNumber: b.orderNumber, line: raw, requestedBy: userID,
		variant: manualVariant(deref(b.line.SKU), b.line.Properties),
	})
	return customStart{build: build, brand: b.brand}, status, problem
}
