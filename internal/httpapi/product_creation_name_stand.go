package httpapi

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/namestand"
	"github.com/Optiminastic/tensor-core/internal/photoframe"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// The store's names for the Memory Name Stand's inputs, as normalisePropKey
// reads them (T3DPS-118093: name, photo, border-colour).
const (
	mnsSKU       = "MNS"
	mnsKeyName   = "name"
	mnsKeyPhoto  = "photo"
	mnsKeyBorder = "border colour"
)

// nameStandRequest is the JSON form: an order, and what the operator changed.
type nameStandRequest struct {
	OrderNumber string `json:"order_number"`
	Format      string `json:"format"`
	// Item picks the stand when the order has more than one, from 1.
	Item  int          `json:"item"`
	Name  string       `json:"name"`
	Size  string       `json:"size"`
	Photo *photoAdjust `json:"photo"`
}

// nameStandSummary is what was used, sent back in X-Name-Stand.
type nameStandSummary struct {
	Order        string  `json:"order"`
	Item         int     `json:"item"`
	Items        int     `json:"items"`
	Name         string  `json:"name"`
	Border       string  `json:"border"`
	LengthMM     float64 `json:"length_mm"`
	Size         string  `json:"size"`
	SizeW        float64 `json:"size_w_mm"`
	SizeH        float64 `json:"size_h_mm"`
	SizeChosen   bool    `json:"size_chosen"`
	Box          string  `json:"box"`
	PhotoDPI     int     `json:"photo_dpi"`
	PhotoQuality string  `json:"photo_quality"`
}

// mnsOrderValues are one stand's inputs.
type mnsOrderValues struct {
	name, photo, border string
}

// nameStand builds the stand's photo print: the polaroid, sized by the
// name's length, on A4 - from an order (JSON) or from a name and a photo the
// operator gives (multipart).
func (s *Server) nameStand(c *gin.Context) {
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		s.nameStandUploaded(c)
		return
	}
	var req nameStandRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OrderNumber) == "" {
		detail(c, http.StatusUnprocessableEntity, "Enter the order number.")
		return
	}
	format, ok := secretFrameFormat(c, req.Format)
	if !ok {
		return
	}
	order, ok := s.secretFrameOrder(c, req.OrderNumber)
	if !ok {
		return
	}
	stands, problem := mnsValues(order)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return
	}
	item, v, ok := pickStand(c, stands, req.Item)
	if !ok {
		return
	}
	print, sum, ok := nameStandPrint(c, v, req.Name, req.Size, nil)
	if !ok {
		return
	}
	applyAdjust(&print.Photo, req.Photo)
	sum.Order, sum.Item, sum.Items = order.OrderNumber, item, len(stands)
	writeNameStand(c, print, sum, format)
}

// nameStandUploaded is the manual form. With from_order=true the order is
// read and only what was sent replaces it; otherwise the order number, if
// any, only names the file.
func (s *Server) nameStandUploaded(c *gin.Context) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadedPhotoBytes+(1<<20))
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The uploaded photo could not be read; send a smaller photo.")
		return
	}
	format, ok := secretFrameFormat(c, c.PostForm("format"))
	if !ok {
		return
	}
	var v mnsOrderValues
	sum := nameStandSummary{Order: "CUSTOM", Item: 1, Items: 1}
	if n := strings.TrimSpace(c.PostForm("order_number")); n != "" && c.PostForm("from_order") == "true" {
		order, ok := s.secretFrameOrder(c, n)
		if !ok {
			return
		}
		stands, problem := mnsValues(order)
		if problem != "" {
			detail(c, http.StatusUnprocessableEntity, problem)
			return
		}
		want, _ := strconv.Atoi(strings.TrimSpace(c.PostForm("item")))
		item, picked, ok := pickStand(c, stands, want)
		if !ok {
			return
		}
		v, sum.Order, sum.Item, sum.Items = picked, order.OrderNumber, item, len(stands)
	} else if n != "" {
		sum.Order = n
	}
	var upload image.Image
	if header, err := c.FormFile("image_1"); err == nil {
		if header.Size > maxUploadedPhotoBytes {
			detail(c, http.StatusUnprocessableEntity, "The photo is larger than 15 MB.")
			return
		}
		if upload, err = decodeUpload(header); err != nil {
			detail(c, http.StatusUnprocessableEntity, "The photo is not a JPEG, PNG, WebP or HEIC image.")
			return
		}
	}
	print, built, ok := nameStandPrint(c, v, c.PostForm("name"), c.PostForm("size"), upload)
	if !ok {
		return
	}
	applyAdjust(&print.Photo, formAdjust(c, "photo1"))
	built.Order, built.Item, built.Items = sum.Order, sum.Item, sum.Items
	writeNameStand(c, print, built, format)
}

// mnsValues reads every Memory Name Stand line of an order: the lines whose
// SKU is MNS, or failing that the ones carrying a name and a photo.
func mnsValues(order gen.Order) ([]mnsOrderValues, string) {
	var lines []production.LineItem
	if err := json.Unmarshal(order.LineItems, &lines); err != nil {
		return nil, "This order's line items could not be read."
	}
	var bySKU, fallback []mnsOrderValues
	for _, li := range lines {
		v := mnsOrderValues{}
		for _, p := range li.Properties {
			value := strings.TrimSpace(p.Value)
			switch normalisePropKey(p.Name) {
			case mnsKeyName:
				v.name = value
			case mnsKeyPhoto:
				v.photo = value
			case mnsKeyBorder:
				v.border = value
			}
		}
		if li.SKU != nil && isMNSSKU(*li.SKU) {
			bySKU = append(bySKU, v)
		} else if v.name != "" && v.photo != "" {
			fallback = append(fallback, v)
		}
	}
	if len(bySKU) > 0 {
		return bySKU, ""
	}
	if len(fallback) > 0 {
		return fallback, ""
	}
	return nil, fmt.Sprintf("Order %s has no Memory Name Stand.", order.OrderNumber)
}

func isMNSSKU(sku string) bool {
	sku = strings.ToUpper(strings.TrimSpace(sku))
	return sku == mnsSKU || strings.HasPrefix(sku, mnsSKU+"-")
}

// pickStand is stand number want (from 1); 0 means the first.
func pickStand(c *gin.Context, stands []mnsOrderValues, want int) (int, mnsOrderValues, bool) {
	if want <= 0 {
		want = 1
	}
	if want > len(stands) {
		detail(c, http.StatusUnprocessableEntity,
			fmt.Sprintf("The order has %d Memory Name Stand(s); there is no number %d.", len(stands), want))
		return 0, mnsOrderValues{}, false
	}
	return want, stands[want-1], true
}

// nameStandPrint settles the name (the operator's, else the order's), the
// size (the operator's, else by the name's length) and the photo (the
// upload, else the order's).
func nameStandPrint(c *gin.Context, v mnsOrderValues, name, size string, upload image.Image) (namestand.Print, nameStandSummary, bool) {
	clean := namestand.CleanName(firstNonEmpty(strings.TrimSpace(name), v.name))
	if clean == "" {
		detail(c, http.StatusUnprocessableEntity, "Enter the name: none was given, and the order has none (only A-Z, 0-9 and & print).")
		return namestand.Print{}, nameStandSummary{}, false
	}
	length, err := namestand.Length(clean)
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("The name cannot be printed: %v.", err))
		return namestand.Print{}, nameStandSummary{}, false
	}
	chosen := namestand.SizeFor(length)
	picked := false
	if strings.TrimSpace(size) != "" {
		s, ok := namestand.SizeByID(size)
		if !ok {
			detail(c, http.StatusUnprocessableEntity, "The size must be Small, Medium or Large.")
			return namestand.Print{}, nameStandSummary{}, false
		}
		chosen, picked = s, true
	}
	print := namestand.Print{Size: chosen}
	if upload != nil {
		print.Photo = photoframe.Photo{Image: upload, Zoom: 1}
	} else {
		if v.photo == "" {
			detail(c, http.StatusUnprocessableEntity, "There is no photo: upload one.")
			return namestand.Print{}, nameStandSummary{}, false
		}
		img, err := fetchPhotoFast(c.Request.Context(), v.photo)
		if err != nil {
			detail(c, http.StatusBadGateway, fmt.Sprintf("Could not load the photo: %v", err))
			return namestand.Print{}, nameStandSummary{}, false
		}
		print.Photo = photoframe.Photo{Image: img, Zoom: 1}
	}
	return print, nameStandSummary{
		Name: clean, Border: v.border, LengthMM: math.Round(length*10) / 10,
		Size: chosen.ID, SizeW: chosen.W, SizeH: chosen.H, SizeChosen: picked, Box: namestand.Box(length),
	}, true
}

// writeNameStand sends the preview PNG or the print PDF, with what was used
// in X-Name-Stand.
func writeNameStand(c *gin.Context, print namestand.Print, sum nameStandSummary, format string) {
	dpi := print.PhotoDPI()
	sum.PhotoDPI = int(math.Round(dpi))
	sum.PhotoQuality = "sharp"
	if dpi < namestand.LowDPI {
		sum.PhotoQuality = "blurry"
	}
	header, _ := json.Marshal(sum)
	var out []byte
	var err error
	contentType := "image/png"
	if format == "pdf" {
		out, err = namestand.PDF([]namestand.Print{print})
		contentType = "application/pdf"
	} else {
		out, err = print.PNG()
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the Memory Name Stand photo print.")
		return
	}
	c.Header("X-Name-Stand", string(header))
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`,
		fmt.Sprintf("%s_MNS_%s_%s.%s", safeFilePart(sum.Order), safeFilePart(sum.Name), sum.Size, format)))
	c.Data(http.StatusOK, contentType, out)
}
