package httpapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

func TestParseOrderNumbersSplitsOnCommasAndSpaces(t *testing.T) {
	got := parseOrderNumbers(" 116324,115443  117584;116324 , T3DPS-1 ")
	want := []string{"116324", "115443", "117584", "T3DPS-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func sheetLine(sku string, qty int, props ...string) production.LineItem {
	li := production.LineItem{SKU: &sku, Quantity: qty}
	for i := 0; i+1 < len(props); i += 2 {
		li.Properties = append(li.Properties, production.LineProp{Name: props[i], Value: props[i+1]})
	}
	return li
}

// The sizes are the ones measured off the shop's sample sheet.
func TestEachProductPrintsAtItsOwnSize(t *testing.T) {
	cases := []struct {
		li   production.LineItem
		want photoSpec
	}{
		{sheetLine("T3DPS-DUO-3", 1), photoSpec{w: 65, h: 105}},
		{sheetLine("PFM-2", 1), photoSpec{w: 56.6, h: 59.7}},
		{sheetLine("FCF-2N1F-ST", 1), photoSpec{w: 106, h: 80}},
		{sheetLine("FCF-2N2F-MG", 1), photoSpec{w: 106, h: 80}},
		{sheetLine("FCF-3N2F-ST", 1, "names_count", "3", "photo_frames", "2"), photoSpec{w: 89, h: 67}},
		{sheetLine("FCF-3N3F-MG", 1), photoSpec{w: 89, h: 67}},
		{sheetLine("FCF-4N4F-ST", 1), photoSpec{w: 71, h: 54}},
		{sheetLine("FCF-5N2F-ST", 1), photoSpec{w: 71, h: 54}},
		{sheetLine("FCF-6N6F-MG", 1), photoSpec{w: 71, h: 54}},
		{sheetLine("FCF-BLU", 1, "names_count", "2"), photoSpec{w: 106, h: 80}},
		{sheetLine("FCF-BLU", 1, "names_count", "3"), photoSpec{w: 89, h: 67}},
		{sheetLine("FCF-BLU", 1, "names_count", "6"), photoSpec{w: 71, h: 54}},
		{sheetLine("TSM-BLK", 1, "batch_size", "Large"), photoSpec{w: 51, h: 51, circle: true}},
		{sheetLine("TSM-BLK", 1, "batch_size", "Small"), photoSpec{w: 41, h: 41, circle: true}},
	}
	for _, c := range cases {
		got, problem, ok := photoSpecFor(c.li, builtinRulesForSKU)
		if !ok || problem != "" || got != c.want {
			t.Errorf("%s: %+v %q %v, want %+v", *c.li.SKU, got, problem, ok, c.want)
		}
	}
	if _, _, ok := photoSpecFor(sheetLine("DNPF-GLD", 1), builtinRulesForSKU); ok {
		t.Error("a DNP frame is not a sheet photo product")
	}
	if _, problem, _ := photoSpecFor(sheetLine("FCF-BLU", 1, "names_count", "7"), builtinRulesForSKU); problem == "" {
		t.Error("an unknown names count must be named, not guessed")
	}
}

func TestOrderPhotosTakesEveryPhotoOncePerCopy(t *testing.T) {
	lines := []production.LineItem{
		sheetLine("PFM-1", 2, "PHOTO - 1", "https://x/a.jpg", "TEXT - 1", "HI"),
		sheetLine("T3DPS-DUO-1", 1, "_has_gpo", "https://x/hidden", "PHOTO", "https://x/b.jpg"),
		sheetLine("FCF-RED", 1, "names_count", "6"),
		sheetLine("DNPF-GLD", 1, "LEFT PHOTO", "https://x/c.jpg"),
	}
	raw, _ := json.Marshal(lines)
	photos, skipped := orderPhotos(gen.Order{OrderNumber: "T3DPS-116894", LineItems: raw}, builtinRulesForSKU, nil)
	if len(photos) != 3 || photos[0].url != "https://x/a.jpg" || photos[2].url != "https://x/b.jpg" {
		t.Fatalf("photos = %+v", photos)
	}
	if photos[0].label != "116894 PFM-1" {
		t.Fatalf("label = %q", photos[0].label)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "carries no photo") {
		t.Fatalf("skipped = %v", skipped)
	}
}

// A registry size wins over the built-in one, and a field rule over the
// default.
func TestRegistryRulesOverrideTheBuiltInSizes(t *testing.T) {
	registry := func(sku string) []photoRule {
		if sku == "PFM-1" {
			return []photoRule{
				{WidthMM: 70, HeightMM: 70, Shape: shapeRect, WhenField: "Magnet Size", WhenValue: "big"},
				{WidthMM: 50, HeightMM: 50, Shape: shapeRect},
			}
		}
		return builtinRulesForSKU(sku)
	}
	big, _, _ := photoSpecFor(sheetLine("PFM-1", 1, "magnet size", "BIG"), registry)
	small, _, _ := photoSpecFor(sheetLine("PFM-1", 1), registry)
	duo, _, _ := photoSpecFor(sheetLine("T3DPS-DUO-1", 1), registry)
	if big != (photoSpec{w: 70, h: 70}) || small != (photoSpec{w: 50, h: 50}) || duo != (photoSpec{w: 65, h: 105}) {
		t.Fatalf("big %+v small %+v duo %+v", big, small, duo)
	}
}

// 2 names with 2 frames is the one crossword whose photo can need the smaller
// size, so its label says to check.
func TestATwoNameTwoFrameCrosswordIsMarkedToCheck(t *testing.T) {
	lines := []production.LineItem{
		sheetLine("FCF-2N2F-ST", 1, "photo_1", "https://x/a.jpg"),
		sheetLine("FCF-3N2F-ST", 1, "photo_1", "https://x/b.jpg"),
	}
	raw, _ := json.Marshal(lines)
	photos, _ := orderPhotos(gen.Order{OrderNumber: "117600", LineItems: raw}, builtinRulesForSKU, nil)
	if len(photos) != 2 || !strings.HasSuffix(photos[0].label, "check size") || strings.Contains(photos[1].label, "check") {
		t.Fatalf("photos = %+v", photos)
	}
}
