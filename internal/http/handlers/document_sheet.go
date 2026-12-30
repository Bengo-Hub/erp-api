package handlers

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
)

// maxSheetBody bounds the tables a page sends to be printed.
const maxSheetBody = 4 << 20

// PrintSheet turns the tables a page shows into a file with the company's letterhead
// (POST /documents/sheet?format=pdf|xlsx|csv). It reads nothing from the database but the branding:
// the caller sends what they already see, so it needs a login and no further permission.
func (h *DocumentsHandler) PrintSheet(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	format, err := docs.FormatFromString(defaultStr(r.URL.Query().Get("format"), "pdf"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var sheet docs.Sheet
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSheetBody)).Decode(&sheet); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "The print-out is too large or incomplete. Choose a shorter period or a filter.")
		return
	}
	ti := h.tenantInfo(r.Context(), scope.TenantID)
	now := ti.Now()
	body, mime, err := docs.GenerateSheet(sheet, docs.SheetBrand{Name: ti.Name, Address: ti.Address, LogoURL: ti.LogoURL, PrimaryColor: ti.PrimaryColor, Now: now}, format)
	if err != nil {
		writeServiceError(w, h.log, err, "prepare the print-out")
		return
	}
	streamDownload(w, body, mime, sheetFileName(sheet.Title, now)+"."+string(format))
}

// sheetFileName makes a file name of a title and a day: "weekly-rota-20261228".
func sheetFileName(title string, day time.Time) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r))
	})
	return strings.Join(append(words, day.Format("20060102")), "-")
}
