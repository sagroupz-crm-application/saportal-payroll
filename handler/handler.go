// Package handler — handler.go: salary structures and monthly payslips.
// Payslip math (per user, per month):
//
//	working_days   = days in month excluding Sundays and company holidays
//	present_days   = distinct days with a check-in OR an approved non-office day
//	leave_days     = approved leave overlapping the month
//	lop_days       = max(0, working_days − present_days − leave_days)
//	lop_amount     = gross / working_days × lop_days
//	net_pay        = gross − PF − PT − lop_amount
package handler

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"payroll/services"
)

// Handler bundles dependencies shared by every HTTP handler.
type Handler struct{ DB *services.Pool }

func (h *Handler) rootOrg(ctx context.Context, orgID uuid.UUID) (uuid.UUID, error) {
	var root uuid.UUID
	err := h.DB.QueryRow(ctx, `
		WITH RECURSIVE up AS (
			SELECT id, parent_id FROM organizations WHERE id = $1
			UNION ALL
			SELECT o.id, o.parent_id FROM organizations o JOIN up u ON o.id = u.parent_id
		) SELECT id FROM up WHERE parent_id IS NULL LIMIT 1`, orgID).Scan(&root)
	return root, err
}

// monthBounds normalizes "2026-11" to [first, last] of the month.
func monthBounds(month string) (string, string, error) {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return "", "", err
	}
	first := t.Format("2006-01-02")
	last := t.AddDate(0, 1, -1).Format("2006-01-02")
	return first, last, nil
}

// ---- salary structures -------------------------------------------------------

type structure struct {
	UserID        uuid.UUID
	UserName      string
	Basic         float64
	HRA           float64
	Conv          float64
	Med           float64
	Spl           float64
	PF            float64
	PT            float64
	EffectiveFrom string
	Active        bool
}

const structureSelect = `
	SELECT s.user_id, u.name, s.basic, s.hra, s.conveyance, s.medical, s.special,
	       s.pf, s.professional_tax, s.effective_from, s.is_active
	FROM salary_structures s
	JOIN users u ON u.id = s.user_id`

func (h *Handler) scanStructures(q services.Querier, ctx context.Context, sql string, args ...any) ([]map[string]any, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var s structure
		if err := rows.Scan(&s.UserID, &s.UserName, &s.Basic, &s.HRA, &s.Conv, &s.Med,
			&s.Spl, &s.PF, &s.PT, &s.EffectiveFrom, &s.Active); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"user_id": s.UserID, "user_name": s.UserName,
			"basic": s.Basic, "hra": s.HRA, "conveyance": s.Conv,
			"medical": s.Med, "special": s.Spl, "pf": s.PF,
			"professional_tax": s.PT, "effective_from": s.EffectiveFrom,
			"is_active": s.Active,
		})
	}
	return out, nil
}

// ListStructures returns the salary structure catalog (field staff: own only).
func (h *Handler) ListStructures(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	scopeOwn := p.Role.IsFieldStaff()
	uid := r.URL.Query().Get("user_id")
	if scopeOwn {
		uid = p.UserID.String()
	}
	out, err := h.scanStructures(h.DB, r.Context(), structureSelect+`
		WHERE org_in_subtree(s.org_id, $1)
		  AND ($2::text = '' OR s.user_id = $2::uuid)
		ORDER BY u.name, s.effective_from DESC`, p.OrgID, uid)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// UpsertStructure creates or replaces a user's structure effective today.
func (h *Handler) UpsertStructure(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		UserID     uuid.UUID `json:"user_id"`
		Basic      float64   `json:"basic"`
		HRA        float64   `json:"hra"`
		Conveyance float64   `json:"conveyance"`
		Medical    float64   `json:"medical"`
		Special    float64   `json:"special"`
		PF         float64   `json:"pf"`
		ProfTax    float64   `json:"professional_tax"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.UserID == uuid.Nil {
		services.Error(w, r, services.BadRequest("user_id is required"))
		return
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO salary_structures
		    (org_id, user_id, basic, hra, conveyance, medical, special, pf, professional_tax)
		SELECT u.org_id, $2, $3, $4, $5, $6, $7, $8, $9
		FROM users u WHERE u.id = $2 AND org_in_subtree(u.org_id,$1)
		ON CONFLICT (user_id, effective_from) DO UPDATE SET
		  basic = EXCLUDED.basic, hra = EXCLUDED.hra, conveyance = EXCLUDED.conveyance,
		  medical = EXCLUDED.medical, special = EXCLUDED.special, pf = EXCLUDED.pf,
		  professional_tax = EXCLUDED.professional_tax, is_active = true, updated_at = now()
		RETURNING id`,
		p.OrgID, req.UserID, req.Basic, req.HRA, req.Conveyance, req.Medical,
		req.Special, req.PF, req.ProfTax).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"id": id})
}

// ---- payslip generation --------------------------------------------------------

// GeneratePayslips computes draft payslips for every active user with a
// structure. Drafts are regenerated on re-run; finalized payslips are locked.
func (h *Handler) GeneratePayslips(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Month string `json:"month"` // YYYY-MM
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	first, last, err := monthBounds(req.Month)
	if err != nil {
		services.Error(w, r, services.BadRequest("month must be YYYY-MM"))
		return
	}
	root, err := h.rootOrg(r.Context(), p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}

	// Eligible users: active, with the latest active structure as of month end.
	users, err := h.scanStructures(h.DB, r.Context(), `
		SELECT DISTINCT ON (s.user_id) s.user_id, u.name, s.basic, s.hra, s.conveyance,
		       s.medical, s.special, s.pf, s.professional_tax, s.effective_from, s.is_active
		FROM salary_structures s
		JOIN users u ON u.id = s.user_id
		WHERE org_in_subtree(s.org_id, $1) AND s.is_active AND u.is_active
		  AND s.effective_from <= $2::date
		ORDER BY s.user_id, s.effective_from DESC`, p.OrgID, last)
	if err != nil {
		services.Error(w, r, err)
		return
	}

	created, skipped := 0, 0
	for _, u := range users {
		uid := u["user_id"].(uuid.UUID)
		var working, present, leaveDays float64
		err := h.DB.QueryRow(r.Context(), `
			SELECT
			  (SELECT COALESCE(count(*), 0)
			     FROM generate_series($2::date, $3::date, interval '1 day') d
			    WHERE EXTRACT(ISODOW FROM d) <> 7
			      AND NOT EXISTS (SELECT 1 FROM holidays hl WHERE hl.org_id = $4
			                      AND hl.day = d::date AND NOT hl.is_optional)),
			  (SELECT count(*) FROM (
			     SELECT dl.day FROM daily_logs dl
			     WHERE dl.user_id = $1 AND dl.day BETWEEN $2::date AND $3::date
			       AND (dl.check_in_at IS NOT NULL OR dl.approval = 'approved')
			     UNION
			     SELECT rg.day FROM regularizations rg
			     WHERE rg.user_id = $1 AND rg.day BETWEEN $2::date AND $3::date
			       AND rg.status = 'approved'
			  ) present_days),
			  (SELECT COALESCE(SUM(lr.days), 0)
			     FROM leave_requests lr
			    WHERE lr.user_id = $1 AND lr.status = 'approved'
			      AND lr.from_day <= $3::date AND lr.to_day >= $2::date)`,
			uid, first, last, root).Scan(&working, &present, &leaveDays)
		if err != nil {
			services.Error(w, r, err)
			return
		}

		gross := u["basic"].(float64) + u["hra"].(float64) + u["conveyance"].(float64) +
			u["medical"].(float64) + u["special"].(float64)
		lopDays := working - present - leaveDays
		if lopDays < 0 {
			lopDays = 0
		}
		var lopAmount float64
		if working > 0 {
			lopAmount = gross / working * lopDays
		}
		deductions := u["pf"].(float64) + u["professional_tax"].(float64) + lopAmount
		net := gross - deductions

		affected := false
		err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
			// Serialize regeneration of one employee/month. A new payslip receives
			// a number only when that document type is configured; regeneration
			// always preserves the original number.
			if _, err := q.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))`, uid.String(), first); err != nil {
				return err
			}
			var exists bool
			if err := q.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM payslips WHERE user_id=$1 AND month=$2::date)`, uid, first).Scan(&exists); err != nil {
				return err
			}
			var payslipNumber *string
			if !exists {
				if err := q.QueryRow(r.Context(), `SELECT allocate_number_series($1,'payslip',$2)`,
					p.OrgID, map[string]string{"date": first}).Scan(&payslipNumber); err != nil {
					return err
				}
			}
			tag, err := q.Exec(r.Context(), `
				INSERT INTO payslips
				    (org_id, user_id, month, working_days, present_days, leave_days,
				     lop_days, gross, lop_amount, total_deductions, net_pay, generated_by, payslip_number)
				VALUES (COALESCE((SELECT org_id FROM users WHERE id = $2), $1), $2, $3::date, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
				ON CONFLICT (user_id, month) DO UPDATE SET
				  working_days = EXCLUDED.working_days, present_days = EXCLUDED.present_days,
				  leave_days = EXCLUDED.leave_days, lop_days = EXCLUDED.lop_days,
				  gross = EXCLUDED.gross, lop_amount = EXCLUDED.lop_amount,
				  total_deductions = EXCLUDED.total_deductions, net_pay = EXCLUDED.net_pay,
				  generated_by = EXCLUDED.generated_by, generated_at = now(), updated_at = now()
				WHERE payslips.status = 'draft'`,
				p.OrgID, uid, first, int(working), present, leaveDays, lopDays,
				gross, lopAmount, deductions, net, p.UserID, payslipNumber)
			affected = err == nil && tag.RowsAffected() > 0
			return err
		})
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if affected {
			created++
		} else {
			skipped++
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"month": req.Month, "generated": created, "locked": skipped})
}

// ---- payslip queries ------------------------------------------------------------

const payslipSelect = `
	SELECT ps.id, ps.payslip_number, ps.user_id, u.name, u.employee_code, ps.month, ps.working_days,
	       ps.present_days, ps.leave_days, ps.lop_days, ps.gross, ps.lop_amount,
	       ps.total_deductions, ps.net_pay, ps.status::text, ps.generated_at, ps.finalized_at
	FROM payslips ps
	JOIN users u ON u.id = ps.user_id`

func (h *Handler) ListPayslips(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	scopeOwn := p.Role.IsFieldStaff()
	uid := q.Get("user_id")
	if scopeOwn {
		uid = p.UserID.String()
	}
	month := q.Get("month")
	monthArg := ""
	if month != "" {
		first, _, err := monthBounds(month)
		if err != nil {
			services.Error(w, r, services.BadRequest("month must be YYYY-MM"))
			return
		}
		monthArg = first
	}
	rows, err := h.DB.Query(r.Context(), payslipSelect+`
		WHERE (
		    ($6 AND ps.user_id = NULLIF($2,'')::uuid)
		    OR (NOT $6 AND org_in_subtree(ps.org_id, $1) AND ($2::text = '' OR ps.user_id = NULLIF($2,'')::uuid))
		  )
		  AND ($3::text = '' OR ps.month = $3::date)
		ORDER BY ps.month DESC, u.name LIMIT $4 OFFSET $5`,
		p.OrgID, uid, monthArg, pg.Limit, pg.Offset, scopeOwn)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, uid2 uuid.UUID
		var payslipNumber *string
		var uname, emp, status string
		var monthT time.Time
		var genAt, finAt *time.Time
		var working int
		var present, leave, lop, gross, lopAmt, ded, net float64
		if err := rows.Scan(&id, &payslipNumber, &uid2, &uname, &emp, &monthT, &working, &present,
			&leave, &lop, &gross, &lopAmt, &ded, &net, &status, &genAt, &finAt); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "payslip_number": payslipNumber, "user_id": uid2, "user_name": uname, "employee_code": emp,
			"month": monthT, "working_days": working, "present_days": present,
			"leave_days": leave, "lop_days": lop, "gross": gross, "lop_amount": lopAmt,
			"total_deductions": ded, "net_pay": net, "status": status,
			"generated_at": genAt, "finalized_at": finAt,
		})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// GetPayslip returns one payslip with its structure breakdown.
func (h *Handler) GetPayslip(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var uid uuid.UUID
	var payslipNumber *string
	var uname, emp, status string
	var monthT time.Time
	var working int
	var present, leave, lop, gross, lopAmt, ded, net float64
	var genAt, finAt *time.Time
	err := h.DB.QueryRow(r.Context(), payslipSelect+`
		WHERE ps.id = $1 AND (ps.user_id = $3 OR org_in_subtree(ps.org_id, $2))`,
		id, p.OrgID, p.UserID).Scan(&id, &payslipNumber, &uid, &uname, &emp, &monthT, &working, &present,
		&leave, &lop, &gross, &lopAmt, &ded, &net, &status, &genAt, &finAt)
	if err != nil {
		services.Error(w, r, services.NotFound("payslip not found"))
		return
	}
	if p.Role.IsFieldStaff() && uid != p.UserID {
		services.Error(w, r, services.Forbidden("not your payslip"))
		return
	}
	// Component breakdown from the structure in effect at the end of that month.
	components := map[string]any{}
	crows, cerr := h.DB.Query(r.Context(), `
		SELECT basic, hra, conveyance, medical, special, pf, professional_tax
		FROM salary_structures
		WHERE user_id = $1 AND effective_from <= $2::date
		ORDER BY effective_from DESC LIMIT 1`, uid, monthT.AddDate(0, 1, -1).Format("2006-01-02"))
	if cerr == nil {
		defer crows.Close()
		if crows.Next() {
			var b, h, cv, m, sp, pf, pt float64
			if err := crows.Scan(&b, &h, &cv, &m, &sp, &pf, &pt); err == nil {
				components = map[string]any{"basic": b, "hra": h, "conveyance": cv,
					"medical": m, "special": sp, "pf": pf, "professional_tax": pt}
			}
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"id": id, "payslip_number": payslipNumber, "user_id": uid, "user_name": uname, "employee_code": emp, "month": monthT,
		"working_days": working, "present_days": present, "leave_days": leave,
		"lop_days": lop, "gross": gross, "lop_amount": lopAmt,
		"total_deductions": ded, "net_pay": net, "status": status, "components": components,
	})
}

// FinalizePayslip locks a draft payslip (HR).
func (h *Handler) FinalizePayslip(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE payslips SET status = 'finalized', finalized_by = $3,
		       finalized_at = now(), updated_at = now()
		WHERE id = $1 AND org_in_subtree(org_id, $2) AND status = 'draft'`,
		services.IDFromPath(r, "id"), p.OrgID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("payslip not found or already finalized"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "finalized"})
}

// ExportPayslips streams the month payroll as CSV for finance/banks.
func (h *Handler) ExportPayslips(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	first, _, err := monthBounds(r.URL.Query().Get("month"))
	if err != nil {
		services.Error(w, r, services.BadRequest("month must be YYYY-MM"))
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT u.employee_code, u.name, ps.working_days, ps.present_days, ps.leave_days,
		       ps.lop_days, ps.gross, ps.lop_amount, ps.total_deductions, ps.net_pay,
		       ps.status::text
		FROM payslips ps JOIN users u ON u.id = ps.user_id
		WHERE org_in_subtree(ps.org_id, $1) AND ps.month = $2::date
		ORDER BY u.name`, p.OrgID, first)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="payroll-`+first[:7]+`.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"employee_code", "name", "working_days", "present_days",
		"leave_days", "lop_days", "gross", "lop_amount", "deductions", "net_pay", "status"})
	for rows.Next() {
		var emp, uname, status string
		var working int
		var present, leave, lop, gross, lopAmt, ded, net float64
		if err := rows.Scan(&emp, &uname, &working, &present, &leave, &lop,
			&gross, &lopAmt, &ded, &net, &status); err != nil {
			continue
		}
		_ = cw.Write([]string{emp, uname, itoa(working), ftoa(present), ftoa(leave),
			ftoa(lop), ftoa(gross), ftoa(lopAmt), ftoa(ded), ftoa(net), status})
	}
	cw.Flush()
}

func ftoa(f float64) string { return fmt.Sprintf("%.2f", f) }
func itoa(i int) string     { return fmt.Sprintf("%d", i) }
