package httpapi

// Editing a custom photo sheet before it is printed.
//
// The page asks for format=layout to learn where every photo's box sits on
// the preview, so each can be clicked, and for format=tile with a photo's key
// to see that one photo large in its box while the operator moves or zooms
// it. Every request may carry the edits so far in "adjust", keyed like the
// boxes, and the PNG and PDF are drawn with them. The keys are the photos'
// places in the run, which the same orders and uploads always give in the
// same order; nothing is stored.

import (
	"bytes"
	"image/png"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/photosheet"
)

// tileDPI draws the editor's single photo large enough to judge a face.
const tileDPI = 150.0

// answerSheetLayout sends where each photo's box is on the preview picture.
func answerSheetLayout(c *gin.Context, sheets []photosheet.Sheet) {
	w, h, boxes := photosheet.PreviewBoxes(sheets, photosheet.PreviewDPI)
	if boxes == nil {
		boxes = []photosheet.PreviewBox{}
	}
	c.JSON(http.StatusOK, gin.H{"width": w, "height": h, "boxes": boxes})
}

// answerPhotoTile sends one photo, as it prints in its box, with its edits.
// Only that photo is fetched (from the cache, after the first preview).
func (s *Server) answerPhotoTile(c *gin.Context, job photoSheetJob, key string) {
	var one []sheetPhoto
	for _, p := range job.photos {
		if p.key == key {
			one = append(one, p)
			break
		}
	}
	if len(one) == 0 {
		detail(c, http.StatusNotFound, "That photo is no longer in this run; build the sheet again.")
		return
	}
	items, failed := downloadSheetPhotos(c.Request.Context(), one, job.adjust)
	if len(items) == 0 {
		msg := "The photo could not be fetched."
		if len(failed) > 0 {
			msg = failed[0]
		}
		detail(c, http.StatusUnprocessableEntity, msg)
		return
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, photosheet.Tile(items[0], tileDPI)); err != nil {
		detail(c, http.StatusInternalServerError, "Could not draw the photo.")
		return
	}
	c.Data(http.StatusOK, "image/png", buf.Bytes())
}
