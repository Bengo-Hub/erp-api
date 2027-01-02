package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs/builders"
	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
)

// PermPayrollManage is held by the people told which tax cards miss figures.
const PermPayrollManage = permPayrollManage

// TaxCardsHandler serves /api/v1/hrm/payroll/tax-cards: everybody's yearly tax deduction card (P9). HR
// sees which months are missing, enters them and sends the cards; an employee opens their own. When they
// go out by themselves is the setting /hrm/payroll-settings/tax-cards.
type TaxCardsHandler struct {
	log      *zap.Logger
	cards    *taxcards.Service
	mail     *payemails.Service
	settings *payrollsettings.Service
	docs     *DocumentsHandler
}

func NewTaxCardsHandler(log *zap.Logger, cards *taxcards.Service, mail *payemails.Service, settings *payrollsettings.Service, d *DocumentsHandler) *TaxCardsHandler {
	return &TaxCardsHandler{log: log.Named("tax_cards"), cards: cards, mail: mail, settings: settings, docs: d}
}

func (h *TaxCardsHandler) RegisterRoutes(r chi.Router) {
	r.Get("/hrm/payroll/tax-cards", h.List)
	r.Put("/hrm/payroll/tax-cards/earlier-months", h.SaveEarlier)
	r.Post("/hrm/payroll/tax-cards/send", h.Send)
	r.Get("/hrm/payroll/tax-cards/me", h.Mine)
	r.Get("/hrm/payroll/tax-cards/me/pdf", h.MyPDF)
	r.Post("/hrm/payroll/tax-cards/me/filed", h.Filed)
	r.Get("/hrm/payroll/tax-cards/{employee_id}", h.Get)
	r.Get("/hrm/payroll/tax-cards/{employee_id}/pdf", h.PDF)
}

// taxYear reads ?year=, last year when it is left out: the one people file for now.
func taxYear(w http.ResponseWriter, r *http.Request) (int, bool) {
	s := r.URL.Query().Get("year")
	if s == "" {
		return time.Now().UTC().Year() - 1, true
	}
	year, err := strconv.Atoi(s)
	if err != nil || year < 2000 || year > 2100 {
		writeError(w, http.StatusBadRequest, "bad_request", "year must be a year like 2026")
		return 0, false
	}
	return year, true
}

// cardState sorts a card for the counts above the list and for ?state=.
func cardState(c payemails.TaxCardRow) string {
	switch {
	case c.Ready:
		return "ready"
	case len(c.Missing) > 0:
		return "missing"
	case len(c.Waiting) > 0:
		return "waiting"
	case c.NoEmployerPIN:
		return "employer"
	}
	return "open" // the year is not over
}

// List is a page of the cards of ?year, with the last e-mail about each: ?state (ready, missing, waiting,
// employer, open) and the filters every list of people has.
func (h *TaxCardsHandler) List(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	year, ok := taxYear(w, r)
	if !ok {
		return
	}
	all, err := h.mail.TaxCards(r.Context(), scope.TenantID, year, peopleFilter(r, scope))
	if err != nil {
		writeServiceError(w, h.log, err, "load the tax cards")
		return
	}
	set, err := h.settings.TaxCards(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "load the tax card settings")
		return
	}
	counts := map[string]int{"ready": 0, "missing": 0, "waiting": 0, "employer": 0, "open": 0, "filed": 0, "no_email": 0}
	state, rows := r.URL.Query().Get("state"), []payemails.TaxCardRow{}
	for _, c := range all {
		counts[cardState(c)]++
		if c.FiledAt != nil {
			counts["filed"]++
		}
		if c.Email == "" {
			counts["no_email"]++
		}
		if state == "" || state == cardState(c) {
			rows = append(rows, c)
		}
	}
	page := pagination.Parse(r)
	total, from := len(rows), min(page.Offset, len(rows))
	rows = rows[from:min(from+page.Limit, total)]
	sendFrom, deadline := set.Value.Dates(year)
	writeJSON(w, http.StatusOK, struct {
		pagination.Response[payemails.TaxCardRow]
		Year     int            `json:"year"`
		Counts   map[string]int `json:"counts"`
		SendFrom string         `json:"send_from"`
		Deadline string         `json:"filing_deadline"`
	}{pagination.NewResponse(rows, total, page), year, counts, sendFrom.Format(time.DateOnly), deadline.Format(time.DateOnly)})
}

func (h *TaxCardsHandler) Get(w http.ResponseWriter, r *http.Request) {
	scope, employee, year, ok := h.chosen(w, r)
	if !ok {
		return
	}
	h.show(w, r, scope, employee, year)
}

func (h *TaxCardsHandler) Mine(w http.ResponseWriter, r *http.Request) {
	scope, employee, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	if year, ok := taxYear(w, r); ok {
		h.show(w, r, scope, employee, year)
	}
}

// chosen reads the employee of the path for somebody who may see everybody's pay.
func (h *TaxCardsHandler) chosen(w http.ResponseWriter, r *http.Request) (RequestScope, uuid.UUID, int, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return scope, uuid.Nil, 0, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "employee_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid employee_id")
		return scope, uuid.Nil, 0, false
	}
	year, ok := taxYear(w, r)
	return scope, id, year, ok
}

// show answers with one card, the years to choose from and the filing deadline. A person without pay in
// the year gets no card, which is not an error.
func (h *TaxCardsHandler) show(w http.ResponseWriter, r *http.Request, scope RequestScope, employee uuid.UUID, year int) {
	cards, err := h.cards.Of(r.Context(), scope.TenantID, year, employee)
	if err != nil {
		writeServiceError(w, h.log, err, "load the tax card")
		return
	}
	years, err := h.cards.Years(r.Context(), scope.TenantID, employee)
	if err != nil {
		writeServiceError(w, h.log, err, "load the years of pay")
		return
	}
	set, err := h.settings.TaxCards(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "load the tax card settings")
		return
	}
	out := map[string]any{"card": nil, "year": year, "years": years}
	if len(cards) > 0 {
		out["card"] = cards[0]
	}
	_, deadline := set.Value.Dates(year)
	out["filing_deadline"] = deadline.Format(time.DateOnly)
	writeJSON(w, http.StatusOK, out)
}

// PDF is the card on KRA's form. HR can open one that misses months; it is marked as a draft.
func (h *TaxCardsHandler) PDF(w http.ResponseWriter, r *http.Request) {
	if scope, employee, year, ok := h.chosen(w, r); ok {
		h.print(w, r, scope, employee, year, true)
	}
}

// MyPDF is the caller's own card, once it is complete: somebody who files with months missing declares
// too little.
func (h *TaxCardsHandler) MyPDF(w http.ResponseWriter, r *http.Request) {
	scope, employee, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	if year, ok := taxYear(w, r); ok {
		h.print(w, r, scope, employee, year, false)
	}
}

func (h *TaxCardsHandler) print(w http.ResponseWriter, r *http.Request, scope RequestScope, employee uuid.UUID, year int, drafts bool) {
	c, err := h.cards.One(r.Context(), scope.TenantID, year, employee)
	if err != nil {
		writeServiceError(w, h.log, err, "load the tax card")
		return
	}
	if !c.Ready && !drafts {
		writeError(w, http.StatusConflict, "not_ready", "Your P9 is not complete yet. "+c.NotReady+". Ask HR when you can expect it")
		return
	}
	f, err := h.docs.taxCardFile(r.Context(), scope.TenantID, *c)
	if err != nil {
		writeServiceError(w, h.log, err, "print the tax card")
		return
	}
	streamDownload(w, f.Body, f.Mime, f.Name)
}

// Filed is somebody saying that their return is filed, or taking it back. It ends the reminders.
func (h *TaxCardsHandler) Filed(w http.ResponseWriter, r *http.Request) {
	scope, employee, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	var b struct {
		Year  int  `json:"year"`
		Filed bool `json:"filed"`
	}
	if !decodeTaxCards(w, r, &b) {
		return
	}
	if err := h.cards.SetFiled(r.Context(), scope.TenantID, b.Year, employee, b.Filed); err != nil {
		writeServiceError(w, h.log, err, "save that the return is filed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"year": b.Year, "filed": b.Filed})
}

// SaveEarlier keeps the pay of months before the payroll was here: {year, people: [{employee_id, months:
// {"1": {...}, "2": {"not_paid": true}, "3": null}}]}.
func (h *TaxCardsHandler) SaveEarlier(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b struct {
		Year   int              `json:"year"`
		People []taxcards.Entry `json:"people"`
	}
	if !decodeTaxCards(w, r, &b) {
		return
	}
	if err := h.cards.SaveEarlier(r.Context(), scope.TenantID, b.Year, b.People, scope.UserID); err != nil {
		writeServiceError(w, h.log, err, "save the earlier months")
		return
	}
	ids := make([]uuid.UUID, len(b.People))
	for i, p := range b.People {
		ids[i] = p.EmployeeID
	}
	cards, err := h.cards.Of(r.Context(), scope.TenantID, b.Year, ids...)
	if err != nil {
		writeServiceError(w, h.log, err, "load the tax cards")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": cards, "year": b.Year})
}

// Send e-mails the cards of a year, or the reminder to file (kind tax_reminder), to the chosen people.
func (h *TaxCardsHandler) Send(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b struct {
		Kind        string      `json:"kind"`
		Year        int         `json:"year"`
		EmployeeIDs []uuid.UUID `json:"employee_ids"`
		Subject     string      `json:"subject"`
		Message     string      `json:"message"`
		SendAt      *time.Time  `json:"send_at"`
		Again       bool        `json:"again"`
	}
	if !decodeTaxCards(w, r, &b) {
		return
	}
	o := payemails.Order{Subject: b.Subject, Message: b.Message, Again: b.Again, By: scope.UserID}
	if b.SendAt != nil {
		o.At = b.SendAt.UTC()
	}
	res, err := h.mail.SendTaxCards(r.Context(), scope.TenantID, b.Kind, b.Year, b.EmployeeIDs, o)
	if err != nil {
		writeServiceError(w, h.log, err, "send the tax cards")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// decodeTaxCards takes a whole company's year at once: 500 people with 12 months fit.
func decodeTaxCards(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the request could not be read: amounts are numbers, months are 1 to 12")
		return false
	}
	return true
}

// taxCardFile prints a card on KRA's form.
func (h *DocumentsHandler) taxCardFile(ctx context.Context, tenantID uuid.UUID, c taxcards.Card) (payemails.File, error) {
	ti := h.tenantInfo(ctx, tenantID)
	amount := func(d decimal.Decimal) string { return builders.Grouped(d.StringFixed(2)) }
	line := func(a taxcards.Amounts) docs.TaxCardLine {
		return docs.TaxCardLine{amount(a.Basic), amount(a.Benefits), amount(a.Quarters), amount(a.Gross),
			amount(a.PensionShare), amount(a.Pension), amount(a.PensionLimit), amount(a.HousingLevy), amount(a.SHIF), amount(a.Medical),
			amount(a.Interest), amount(a.Deductions), amount(a.Chargeable), amount(a.Tax), amount(a.PersonalRelief), amount(a.InsuranceRelief), amount(a.PAYE)}
	}
	f := docs.TaxCardForm{Year: c.Year, Employer: ti.Name, EmployerPIN: cmp.Or(c.EmployerPIN, ti.TaxPIN), MainName: c.LastName, OtherNames: c.FirstNames,
		EmployeePIN: c.TaxPIN, Total: line(c.Total), Draft: c.NotReady}
	first, last := taxcards.PensionLimit(c.Year, 1), taxcards.PensionLimit(c.Year, 12)
	if f.PensionLimit = builders.Grouped(last.String()); !first.Equal(last) {
		f.PensionLimit = builders.Grouped(first.String()) + "/" + f.PensionLimit
	}
	for i, m := range c.Months {
		if m.Source == taxcards.FromPayslip || m.Source == taxcards.Entered {
			f.Months[i] = line(m.Amounts)
		}
	}
	if c.Total.Exempt.IsPositive() {
		f.Note = "Column K is after the disability exemption of Kshs. " + amount(c.Total.Exempt) + "."
	}
	body, err := docs.TaxCardPDF(f)
	title := payemails.TaxCardTitle(c.Year)
	return payemails.File{Name: safeFilename(title+" "+c.Name, "pdf"), Mime: pdfMime, Title: title, Body: body}, err
}
