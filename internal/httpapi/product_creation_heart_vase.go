package httpapi

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/heartvase"
	"github.com/Optiminastic/tensor-core/internal/photoframe"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// The store's names for the Initials Heart Vase's inputs, as normalisePropKey
// reads them: first-initial, second-initial, photo, text-line-one and
// two-line-two (the two lines under the photo; the store names line 2
// "two-line-two", and "text-line-two" is read too in case it is renamed). Orders placed before the
// store had the two lines carry name-of-photo-1 and name-of-photo-2 instead.
const (
	ihvSKU       = "IHV"
	ihvKeyFirst  = "first initial"
	ihvKeySecond = "second initial"
	ihvKeyPhoto  = "photo"
	ihvKeyName1  = "name of photo 1"
	ihvKeyName2  = "name of photo 2"
	ihvKeyLine1  = "text line one"
	ihvKeyLine2  = "two line two"
	ihvKeyLine2b = "text line two"
)

// heartVaseRequest is the JSON form: an order, and what the operator changed.
type heartVaseRequest struct {
	OrderNumber string       `json:"order_number"`
	Format      string       `json:"format"`
	Line1       string       `json:"line_1"`
	Line2       string       `json:"line_2"`
	Photo       *photoAdjust `json:"photo"`
}

// heartVaseSummary is what was used, sent back in X-Heart-Vase.
type heartVaseSummary struct {
	Order        string `json:"order"`
	Initials     string `json:"initials"`
	Line1        string `json:"line_1"`
	Line2        string `json:"line_2"`
	PhotoDPI     int    `json:"photo_dpi"`
	PhotoQuality string `json:"photo_quality"`
}

// ihvOrderValues are the inputs one order carries.
type ihvOrderValues struct {
	first, second, photo, name1, name2, line1, line2 string
}

// heartVase builds the vase's photo print: the polaroid card on A4, from an
// order (JSON) or from text and a photo the operator gives (multipart).
func (s *Server) heartVase(c *gin.Context) {
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		s.heartVaseUploaded(c)
		return
	}
	var req heartVaseRequest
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
	values, problem := ihvValues(order)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return
	}
	card, ok := heartVaseCard(c, values, req.Line1, req.Line2)
	if !ok || !fetchHeartVasePhoto(c, values, &card, nil) {
		return
	}
	applyAdjust(&card.Photo, req.Photo)
	writeHeartVase(c, card, values, format, order.OrderNumber)
}

// heartVaseUploaded is the manual form. With from_order=true the order is
// read and only what was sent replaces it; otherwise the order number, if
// any, only names the file.
func (s *Server) heartVaseUploaded(c *gin.Context) {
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
	var values ihvOrderValues
	name := "CUSTOM"
	if n := strings.TrimSpace(c.PostForm("order_number")); n != "" && c.PostForm("from_order") == "true" {
		order, ok := s.secretFrameOrder(c, n)
		if !ok {
			return
		}
		v, problem := ihvValues(order)
		if problem != "" {
			detail(c, http.StatusUnprocessableEntity, problem)
			return
		}
		values, name = v, order.OrderNumber
	} else if n != "" {
		name = n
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
	card, ok := heartVaseCard(c, values, c.PostForm("line_1"), c.PostForm("line_2"))
	if !ok || !fetchHeartVasePhoto(c, values, &card, upload) {
		return
	}
	applyAdjust(&card.Photo, formAdjust(c, "photo1"))
	writeHeartVase(c, card, values, format, name)
}

// ihvValues reads the vase line of an order: the line whose SKU is IHV, or
// failing that the one carrying both initials and a photo.
func ihvValues(order gen.Order) (ihvOrderValues, string) {
	var lines []production.LineItem
	if err := json.Unmarshal(order.LineItems, &lines); err != nil {
		return ihvOrderValues{}, "This order's line items could not be read."
	}
	var fallback *ihvOrderValues
	for _, li := range lines {
		v := ihvOrderValues{}
		for _, p := range li.Properties {
			value := strings.TrimSpace(p.Value)
			switch normalisePropKey(p.Name) {
			case ihvKeyFirst:
				v.first = value
			case ihvKeySecond:
				v.second = value
			case ihvKeyPhoto:
				v.photo = value
			case ihvKeyName1:
				v.name1 = value
			case ihvKeyName2:
				v.name2 = value
			case ihvKeyLine1:
				v.line1 = value
			case ihvKeyLine2, ihvKeyLine2b:
				v.line2 = value
			}
		}
		if li.SKU != nil && isIHVSKU(*li.SKU) {
			return v, ""
		}
		if fallback == nil && v.first != "" && v.second != "" && v.photo != "" {
			fallback = &v
		}
	}
	if fallback != nil {
		return *fallback, ""
	}
	return ihvOrderValues{}, fmt.Sprintf("Order %s has no Initials Heart Vase.", order.OrderNumber)
}

func isIHVSKU(sku string) bool {
	sku = strings.ToUpper(strings.TrimSpace(sku))
	return sku == ihvSKU || strings.HasPrefix(sku, ihvSKU+"-")
}

// heartVaseCard settles the two lines: the operator's when given, else line 1
// is the order's text-line-one in the script's capitals ("ARKIT & PRIYA" is
// "Arkit & Priya"), or its two names on older orders, and line 2 is the
// order's two-line-two.
func heartVaseCard(c *gin.Context, v ihvOrderValues, line1, line2 string) (heartvase.Card, bool) {
	card := heartvase.Card{
		Line1: strings.TrimSpace(firstNonEmpty(line1, heartvase.Names(v.line1, ""), heartvase.Names(v.name1, v.name2))),
		Line2: strings.TrimSpace(firstNonEmpty(line2, v.line2)),
	}
	if card.Line1 == "" {
		detail(c, http.StatusUnprocessableEntity, "Enter line 1, the names: none was given, and the order has none.")
		return card, false
	}
	return card, true
}

// fetchHeartVasePhoto is the upload when given, else the order's photo.
func fetchHeartVasePhoto(c *gin.Context, v ihvOrderValues, card *heartvase.Card, upload image.Image) bool {
	if upload != nil {
		card.Photo = photoframe.Photo{Image: upload, Zoom: 1}
		return true
	}
	if v.photo == "" {
		detail(c, http.StatusUnprocessableEntity, "There is no photo: upload one.")
		return false
	}
	img, err := fetchPhotoFast(c.Request.Context(), v.photo)
	if err != nil {
		detail(c, http.StatusBadGateway, fmt.Sprintf("Could not load the photo: %v", err))
		return false
	}
	card.Photo = photoframe.Photo{Image: img, Zoom: 1}
	return true
}

// writeHeartVase sends the preview PNG or the print PDF, with what was used
// in X-Heart-Vase.
func writeHeartVase(c *gin.Context, card heartvase.Card, v ihvOrderValues, format, name string) {
	dpi := card.PhotoDPI()
	quality := "sharp"
	if dpi < heartvase.LowDPI {
		quality = "blurry"
	}
	summary, _ := json.Marshal(heartVaseSummary{
		Order: name, Initials: strings.ToUpper(v.first + v.second),
		Line1: card.Line1, Line2: card.Line2, PhotoDPI: int(math.Round(dpi)), PhotoQuality: quality,
	})
	var out []byte
	var err error
	contentType := "image/png"
	if format == "pdf" {
		out, err = card.PDF()
		contentType = "application/pdf"
	} else {
		out, err = card.PNG()
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the Heart Vase photo print.")
		return
	}
	c.Header("X-Heart-Vase", string(summary))
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`,
		fmt.Sprintf("%s_IHV.%s", safeFilePart(name), format)))
	c.Data(http.StatusOK, contentType, out)
}
