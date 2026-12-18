package httpapi

// Custom photo sheets with photos the operator uploads.
//
// A customer sometimes sends no photo, the wrong one, or a better one on
// WhatsApp after ordering. The operator uploads it on Product Creation and
// names the order (or orders) it belongs to; for each of those orders the
// uploaded photos replace the order's own, printed at the size that order's
// product takes. An order named only beside an upload joins the run.
//
// The request is multipart: order_numbers and format as fields, and upload i
// as the file image_i with its orders, comma separated, in orders_i.

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/photoframe"
	"github.com/Optiminastic/tensor-core/internal/photosheet"
)

const (
	// maxSheetUploads bounds the uploaded photos of one run.
	maxSheetUploads = 20
	// maxUploadedPhotoBytes bounds one uploaded photo. The page shrinks a
	// photo before sending it, so a real one is far below this.
	maxUploadedPhotoBytes = 15 << 20
	// maxSheetFormBytes bounds the whole multipart body.
	maxSheetFormBytes = maxSheetUploads * maxUploadedPhotoBytes
)

// sheetUpload is one uploaded photo and the orders it is for.
type sheetUpload struct {
	n      int // 1-based, as the page numbers the rows
	img    image.Image
	orders []string
}

// sheetRequest is a custom photo request, from JSON or multipart.
type sheetRequest struct {
	numbers string
	format  string
	uploads []sheetUpload
	// adjust is the operator's edits by photo key; key picks one photo
	// for format=tile.
	adjust map[string]photosheet.Adjust
	key    string
}

// readSheetRequest reads either request shape. problem is the refusal to
// show the operator.
func readSheetRequest(c *gin.Context) (sheetRequest, string) {
	if !strings.HasPrefix(c.ContentType(), "multipart/") {
		var body struct {
			OrderNumber  string                       `json:"order_number"`
			OrderNumbers string                       `json:"order_numbers"`
			Format       string                       `json:"format"`
			Adjust       map[string]photosheet.Adjust `json:"adjust"`
			Key          string                       `json:"key"`
		}
		_ = c.ShouldBindJSON(&body)
		return sheetRequest{
			numbers: body.OrderNumbers + "," + body.OrderNumber, format: body.Format,
			adjust: body.Adjust, key: body.Key,
		}, ""
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSheetFormBytes)
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		return sheetRequest{}, "The uploaded photos could not be read; send fewer or smaller photos."
	}
	req := sheetRequest{numbers: c.PostForm("order_numbers"), format: c.PostForm("format"), key: c.PostForm("key")}
	if raw := c.PostForm("adjust"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &req.adjust); err != nil {
			return sheetRequest{}, "The photo adjustments could not be read."
		}
	}
	for i := 0; i < maxSheetUploads+1; i++ {
		header, err := c.FormFile("image_" + strconv.Itoa(i))
		if err != nil {
			continue
		}
		if i == maxSheetUploads {
			return sheetRequest{}, fmt.Sprintf("At most %d uploaded photos at a time.", maxSheetUploads)
		}
		n := i + 1
		orders := parseOrderNumbers(c.PostForm("orders_" + strconv.Itoa(i)))
		if len(orders) == 0 {
			return sheetRequest{}, fmt.Sprintf("Uploaded photo %d: enter the order it belongs to.", n)
		}
		if header.Size > maxUploadedPhotoBytes {
			return sheetRequest{}, fmt.Sprintf("Uploaded photo %d is larger than 15 MB.", n)
		}
		img, err := decodeUpload(header)
		if err != nil {
			return sheetRequest{}, fmt.Sprintf("Uploaded photo %d is not a JPEG, PNG, WebP or HEIC image.", n)
		}
		req.uploads = append(req.uploads, sheetUpload{n: n, img: img, orders: orders})
	}
	return req, ""
}

// decodeUpload reads and decodes one uploaded file.
func decodeUpload(header *multipart.FileHeader) (image.Image, error) {
	f, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUploadedPhotoBytes+1))
	if err != nil {
		return nil, err
	}
	return photoframe.DecodePhoto(data)
}

// uploadsByOrder finds the orders the uploads name. It returns each found
// order once, in the order first named, the uploaded photos for each, and
// why an upload's order was not found.
func (s *Server) uploadsByOrder(
	ctx context.Context, slug string, uploads []sheetUpload,
) (orders []gen.Order, photos map[uuid.UUID][]sheetUpload, skipped []string, err error) {
	photos = map[uuid.UUID][]sheetUpload{}
	for _, up := range uploads {
		for _, n := range up.orders {
			order, err := s.store.Q.FindOrderByNumberForBrand(ctx, gen.FindOrderByNumberForBrandParams{
				BrandSlug: &slug, Number: n,
			})
			if isNoRows(err) {
				skipped = append(skipped, fmt.Sprintf("uploaded photo %d: no order %s for this brand", up.n, n))
				continue
			}
			if err != nil {
				return nil, nil, nil, err
			}
			if _, seen := photos[order.ID]; !seen {
				orders = append(orders, order)
			}
			photos[order.ID] = append(photos[order.ID], up)
		}
	}
	return orders, photos, skipped, nil
}
