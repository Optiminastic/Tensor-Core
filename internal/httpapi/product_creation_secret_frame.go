package httpapi

import (
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/photoframe"
	"github.com/Optiminastic/tensor-core/internal/production"
	"github.com/Optiminastic/tensor-core/internal/secretframe"
)

// The store's names for the Secret Message Frame's inputs (Globo options),
// as normalisePropKey reads them. The light-off message is "message" and the
// light-on one "message2": each is shown only for its Light choice.
const (
	smfSKU         = "SMF"
	smfKeyLight    = "light"
	smfKeyMessage  = "message"
	smfKeyMessage2 = "message2"
	smfKeyTop      = "top photo"
	smfKeyBottom   = "bottom photo"
)

// photoAdjust is the operator's zoom and pan for one photo.
type photoAdjust struct {
	Zoom float64 `json:"zoom"`
	PanX float64 `json:"pan_x"`
	PanY float64 `json:"pan_y"`
}

// secretFrameRequest is the JSON form: an order, and anything the operator
// changed on it.
type secretFrameRequest struct {
	OrderNumber string       `json:"order_number"`
	Format      string       `json:"format"`
	Light       string       `json:"light"`
	Message     string       `json:"message"`
	Top         *photoAdjust `json:"top"`
	Bottom      *photoAdjust `json:"bottom"`
}

// secretFrameSummary is what was used, sent back in X-Secret-Frame so the
// page can show it next to the preview.
type secretFrameSummary struct {
	Order      string `json:"order"`
	Light      string `json:"light"`
	Message    int    `json:"message"`
	MessageOff string `json:"message_off"`
	MessageOn  string `json:"message_on"`
	// Sheets is how many sheets the one A4 page holds: 1 (photo) or 2 (photo
	// and secret words, side by side).
	Sheets int `json:"sheets"`
}

// smfOrderValues are the inputs one order carries.
type smfOrderValues struct {
	light             string
	message, message2 string
	top, bottom       string
}

// secretMessageFrame builds a Secret Message Frame's print sheets: from an
// order's photos, Light and message (JSON), or from photos and values the
// operator gives (multipart) - for an order whose customer sent new photos,
// or no order at all.
func (s *Server) secretMessageFrame(c *gin.Context) {
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		s.secretMessageFrameUploaded(c)
		return
	}
	var req secretFrameRequest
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
	values, problem := smfValues(order)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return
	}
	frame, ok := secretFrameChoices(c, values, req.Light, req.Message)
	if !ok {
		return
	}
	if !fetchSecretFramePhotos(c, values, &frame, nil, nil) {
		return
	}
	applyAdjust(&frame.Top, req.Top)
	applyAdjust(&frame.Bottom, req.Bottom)
	writeSecretFrame(c, frame, format, order.OrderNumber)
}

// secretMessageFrameUploaded is the manual form. With from_order=true the
// order is read and only what was sent replaces its values (new photos from
// the customer); otherwise nothing is read and the order number, if any,
// only labels the sheets.
func (s *Server) secretMessageFrameUploaded(c *gin.Context) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2*maxUploadedPhotoBytes+(1<<20))
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The uploaded photos could not be read; send smaller photos.")
		return
	}
	format, ok := secretFrameFormat(c, c.PostForm("format"))
	if !ok {
		return
	}
	var values smfOrderValues
	name := "CUSTOM"
	if n := strings.TrimSpace(c.PostForm("order_number")); n != "" && c.PostForm("from_order") == "true" {
		order, ok := s.secretFrameOrder(c, n)
		if !ok {
			return
		}
		v, problem := smfValues(order)
		if problem != "" {
			detail(c, http.StatusUnprocessableEntity, problem)
			return
		}
		values, name = v, order.OrderNumber
	} else if n != "" {
		name = n
	}
	frame, ok := secretFrameChoices(c, values, c.PostForm("light"), c.PostForm("message"))
	if !ok {
		return
	}
	uploads := [2]image.Image{}
	for i, side := range []string{"top", "bottom"} {
		header, err := c.FormFile("image_" + side)
		if err != nil {
			continue
		}
		if header.Size > maxUploadedPhotoBytes {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("The %s photo is larger than 15 MB.", side))
			return
		}
		img, err := decodeUpload(header)
		if err != nil {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("The %s photo is not a JPEG, PNG, WebP or HEIC image.", side))
			return
		}
		uploads[i] = img
	}
	if !fetchSecretFramePhotos(c, values, &frame, uploads[0], uploads[1]) {
		return
	}
	applyAdjust(&frame.Top, formAdjust(c, "top"))
	applyAdjust(&frame.Bottom, formAdjust(c, "bottom"))
	writeSecretFrame(c, frame, format, name)
}

func secretFrameFormat(c *gin.Context, raw string) (string, bool) {
	format := strings.ToLower(strings.TrimSpace(raw))
	if format == "" {
		format = "png"
	}
	if format != "png" && format != "pdf" {
		detail(c, http.StatusUnprocessableEntity, "Format must be one of: png, pdf.")
		return "", false
	}
	return format, true
}

func (s *Server) secretFrameOrder(c *gin.Context, number string) (gen.Order, bool) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return gen.Order{}, false
	}
	number = strings.TrimSpace(number)
	order, err := s.store.Q.FindOrderByNumberForBrand(c.Request.Context(), gen.FindOrderByNumberForBrandParams{
		BrandSlug: &slug, Number: number,
	})
	if isNoRows(err) {
		detail(c, http.StatusNotFound, fmt.Sprintf("No order %s for this brand.", number))
		return gen.Order{}, false
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the order.")
		return gen.Order{}, false
	}
	return order, true
}

// smfValues reads the Secret Message Frame line of an order: the line whose
// SKU is SMF, or failing that the one carrying a top and bottom photo and a
// Light choice.
func smfValues(order gen.Order) (smfOrderValues, string) {
	var lines []production.LineItem
	if err := json.Unmarshal(order.LineItems, &lines); err != nil {
		return smfOrderValues{}, "This order's line items could not be read."
	}
	var fallback *smfOrderValues
	for _, li := range lines {
		v := smfOrderValues{}
		for _, p := range li.Properties {
			value := strings.TrimSpace(p.Value)
			switch normalisePropKey(p.Name) {
			case smfKeyLight:
				v.light = value
			case smfKeyMessage:
				v.message = value
			case smfKeyMessage2:
				v.message2 = value
			case smfKeyTop:
				v.top = value
			case smfKeyBottom:
				v.bottom = value
			}
		}
		if li.SKU != nil && isSMFSKU(*li.SKU) {
			return v, ""
		}
		if fallback == nil && v.light != "" && (v.top != "" || v.bottom != "") {
			fallback = &v
		}
	}
	if fallback != nil {
		return *fallback, ""
	}
	return smfOrderValues{}, fmt.Sprintf("Order %s has no Secret Message Frame.", order.OrderNumber)
}

func isSMFSKU(sku string) bool {
	sku = strings.ToUpper(strings.TrimSpace(sku))
	return sku == smfSKU || strings.HasPrefix(sku, smfSKU+"-")
}

// parseLight reads ON / OFF, and the yes/no ways a form might say it.
func parseLight(v string) (on, known bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "yes", "true", "1", "with light":
		return true, true
	case "off", "no", "false", "0", "without light":
		return false, true
	}
	return false, false
}

// secretFrameChoices settles Light and the message: the operator's value
// when given, else the order's. A light-on order's message is in message2.
func secretFrameChoices(c *gin.Context, v smfOrderValues, light, message string) (secretframe.Frame, bool) {
	var frame secretframe.Frame
	if on, known := parseLight(light); known {
		frame.LightOn = on
	} else if on, known := parseLight(v.light); known {
		frame.LightOn = on
	} else if strings.TrimSpace(light) != "" || v.light != "" {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Light %q is not ON or OFF.", firstNonEmpty(light, v.light)))
		return frame, false
	} else {
		frame.LightOn = v.message2 != ""
	}

	candidates := []string{v.message, v.message2}
	if frame.LightOn {
		candidates = []string{v.message2, v.message}
	}
	if strings.TrimSpace(message) != "" {
		candidates = []string{message}
	}
	for _, text := range candidates {
		if m, ok := secretframe.FindMessage(text); ok {
			frame.Message = m
			return frame, true
		}
	}
	given := strings.TrimSpace(firstNonEmpty(candidates...))
	if given == "" {
		detail(c, http.StatusUnprocessableEntity, "Choose the message: none was given, and the order has none.")
	} else {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Message %q is not one of the 5 Secret Message Frame messages.", given))
	}
	return frame, false
}

// fetchSecretFramePhotos fills both photos: an upload when given, else the
// order's link, the two downloads at once.
func fetchSecretFramePhotos(
	c *gin.Context, v smfOrderValues, frame *secretframe.Frame, top, bottom image.Image,
) bool {
	type side struct {
		name, link string
		upload     image.Image
		dst        *photoframe.Photo
		err        error
	}
	sides := []*side{{"top", v.top, top, &frame.Top, nil}, {"bottom", v.bottom, bottom, &frame.Bottom, nil}}
	for _, sd := range sides {
		if sd.upload == nil && sd.link == "" {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("There is no %s photo: upload one.", sd.name))
			return false
		}
	}
	var wg sync.WaitGroup
	for _, sd := range sides {
		if sd.upload != nil {
			sd.dst.Image = sd.upload
			continue
		}
		wg.Add(1)
		go func(sd *side) {
			defer wg.Done()
			img, err := fetchPhotoFast(c.Request.Context(), sd.link)
			sd.dst.Image, sd.err = img, err
		}(sd)
	}
	wg.Wait()
	for _, sd := range sides {
		if sd.err != nil {
			detail(c, http.StatusBadGateway, fmt.Sprintf("Could not load the %s photo: %v", sd.name, sd.err))
			return false
		}
	}
	return true
}

func applyAdjust(p *photoframe.Photo, a *photoAdjust) {
	if a == nil {
		return
	}
	p.Zoom, p.PanX, p.PanY = a.Zoom, a.PanX, a.PanY
}

// formAdjust reads <side>_zoom, <side>_pan_x and <side>_pan_y; nil when none is sent.
func formAdjust(c *gin.Context, side string) *photoAdjust {
	read := func(key string) (float64, bool) {
		v, err := strconv.ParseFloat(strings.TrimSpace(c.PostForm(side+"_"+key)), 64)
		return v, err == nil
	}
	zoom, z := read("zoom")
	panX, x := read("pan_x")
	panY, y := read("pan_y")
	if !z && !x && !y {
		return nil
	}
	return &photoAdjust{Zoom: zoom, PanX: panX, PanY: panY}
}

// writeSecretFrame sends the preview PNG or the print PDF, with what was
// used in X-Secret-Frame.
func writeSecretFrame(c *gin.Context, frame secretframe.Frame, format, name string) {
	sheets := 1
	if frame.LightOn {
		sheets = 2
	}
	light := "OFF"
	if frame.LightOn {
		light = "ON"
	}
	summary, _ := json.Marshal(secretFrameSummary{
		Order: name, Light: light, Message: frame.Message.Number,
		MessageOff: frame.Message.Off, MessageOn: frame.Message.On, Sheets: sheets,
	})
	var out []byte
	var err error
	contentType := "image/png"
	if format == "pdf" {
		out, err = frame.PDF(name)
		contentType = "application/pdf"
	} else {
		out, err = frame.PNG()
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the Secret Message Frame sheets.")
		return
	}
	c.Header("X-Secret-Frame", string(summary))
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`,
		fmt.Sprintf("%s_SMF.%s", safeFilePart(name), format)))
	c.Data(http.StatusOK, contentType, out)
}
