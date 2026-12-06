// Goals, quarterly reviews and PLR (performance-linked reward) endpoints.
//
// Lifecycle: draft → pending_head (manager approval) → pending_hr (HR approval)
// → active. Rejected goals go back to draft for correction. Reviewers give
// marks + comments per quarter; PLR generation converts the average review
// score into a gross-salary increment proposal per user.
package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"payroll/services"
)

var goalCategories = map[string]bool{"performance": true, "reward": true, "appraisal": true, "development": true}
var goalStatuses = map[string]bool{"draft": true, "pending_head": true, "pending_hr": true, "active": true, "rejected": true}

type goalRow struct {
	ID             uuid.UUID  `json:"id"`
	UserID         uuid.UUID  `json:"user_id"`
	UserName       string     `json:"user_name"`
	FYYear         string     `json:"fy_year"`
	Title          string     `json:"title"`
	Description    string     `json:"description"`
	Category       string     `json:"category"`
	TargetValue    *float64   `json:"target_value"`
	Unit           string     `json:"unit"`
	WeightagePct   float64    `json:"weightage_pct"`
	Status         string     `json:"status"`
	HeadID         *uuid.UUID `json:"head_id"`
	HeadName       string     `json:"head_name"`
	HeadApprovedAt *time.Time `json:"head_approved_at"`
	HeadComment    string     `json:"head_comment"`
	HRID           *uuid.UUID `json:"hr_id"`
	HRName         string     `json:"hr_name"`
	HRApprovedAt   *time.Time `json:"hr_approved_at"`
	HRComment      string     `json:"hr_comment"`
	CreatedBy      *uuid.UUID `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type reviewRow struct {
	ID          uuid.UUID  `json:"id"`
	Quarter     int        `json:"quarter"`
	Marks       float64    `json:"marks"`
	Comments    string     `json:"comments"`
	ReviewedBy  *uuid.UUID `json:"reviewed_by"`
	Reviewer    string     `json:"reviewer_name"`
	CreatedAt   time.Time  `json:"created_at"`
}

const goalSelect = `SELECT g.id, g.user_id, COALESCE(u.name, u.email, ''), g.fy_year, g.title, COALESCE(g.description,''),
	g.category, g.target_value, COALESCE(g.unit,''), g.weightage_pct, g.status,
	g.head_id, COALESCE(hu.name, hu.email, ''), g.head_approved_at, COALESCE(g.head_comment,''),
	g.hr_id, COALESCE(ru.name, ru.email, ''), g.hr_approved_at, COALESCE(g.hr_comment,''),
	g.created_by, g.created_at, g.updated_at
FROM user_goals g
JOIN users u ON u.id = g.user_id
LEFT JOIN users hu ON hu.id = g.head_id
LEFT JOIN users ru ON ru.id = g.hr_id`

func (h *Handler) goalReviews(ctx context.Context, goalID uuid.UUID) ([]reviewRow, error) {
	rows, err := h.DB.Query(ctx, `SELECT r.id, r.quarter, r.marks, COALESCE(r.comments,''), r.reviewed_by,
		COALESCE(ru.name, ru.email, ''), r.created_at
		FROM goal_reviews r LEFT JOIN users ru ON ru.id = r.reviewed_by
		WHERE r.goal_id = $1 ORDER BY r.quarter`, goalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []reviewRow{}
	for rows.Next() {
		var r reviewRow
		if err := rows.Scan(&r.ID, &r.Quarter, &r.Marks, &r.Comments, &r.ReviewedBy, &r.Reviewer, &r.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, nil
}

func scanGoal(rows interface{ Scan(...any) error }) (goalRow, error) {
	var g goalRow
	err := rows.Scan(&g.ID, &g.UserID, &g.UserName, &g.FYYear, &g.Title, &g.Description, &g.Category,
		&g.TargetValue, &g.Unit, &g.WeightagePct, &g.Status, &g.HeadID, &g.HeadName, &g.HeadApprovedAt,
		&g.HeadComment, &g.HRID, &g.HRName, &g.HRApprovedAt, &g.HRComment, &g.CreatedBy, &g.CreatedAt, &g.UpdatedAt)
	return g, err
}

func isManagerRole(r services.Role) bool {
	return r == services.RoleSuperAdmin || r == services.RoleHRAdmin || r == services.RoleMD || r == services.RoleManager || r == services.RoleLead
}

// GET /api/v1/goals?user_id=&fy_year=&status=
func (h *Handler) ListGoals(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	q := r.URL.Query()
	where := `g.is_active AND g.workspace_id = client_workspace_id($1)`
	args := []any{p.OrgID}
	n := 1
	if !isManagerRole(p.Role) {
		n++
		where += " AND g.user_id = $" + itoa(n)
		args = append(args, p.UserID)
	} else if v := q.Get("user_id"); v != "" {
		uid, err := uuid.Parse(v)
		if err != nil {
			services.Error(w, r, services.BadRequest("invalid user_id"))
			return
		}
		n++
		where += " AND g.user_id = $" + itoa(n)
		args = append(args, uid)
	}
	if v := q.Get("fy_year"); v != "" {
		n++
		where += " AND g.fy_year = $" + itoa(n)
		args = append(args, v)
	}
	if v := q.Get("status"); v != "" {
		if !goalStatuses[v] {
			services.Error(w, r, services.BadRequest("unknown status"))
			return
		}
		n++
		where += " AND g.status = $" + itoa(n)
		args = append(args, v)
	}
	rows, err := h.DB.Query(r.Context(), goalSelect+" WHERE "+where+" ORDER BY g.fy_year DESC, g.created_at DESC LIMIT 300", args...)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	items := []goalRow{}
	for rows.Next() {
		g, err := scanGoal(rows)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		items = append(items, g)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": items})
}

// GET /api/v1/goals/{id}
func (h *Handler) GetGoal(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid id"))
		return
	}
	g, err := scanGoal(h.DB.QueryRow(r.Context(), goalSelect+` WHERE g.id = $1 AND g.is_active AND g.workspace_id = client_workspace_id($2)`, id, p.OrgID))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !isManagerRole(p.Role) && g.UserID != p.UserID {
		services.Error(w, r, services.Forbidden("you can only view your own goals"))
		return
	}
	reviews, err := h.goalReviews(r.Context(), id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": g, "reviews": reviews})
}

// POST /api/v1/goals — managers/HR set goals for users.
func (h *Handler) CreateGoal(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		UserID       uuid.UUID `json:"user_id"`
		FYYear       string    `json:"fy_year"`
		Title        string    `json:"title"`
		Description  string    `json:"description"`
		Category     string    `json:"category"`
		TargetValue  *float64  `json:"target_value"`
		Unit         string    `json:"unit"`
		WeightagePct float64   `json:"weightage_pct"`
		Submit       bool      `json:"submit"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	// Goals are self-set by every individual for their own appraisal and
	// upgradation. Only managers may additionally draft a goal on behalf of
	// a reportee; everyone else always creates their own.
	if !isManagerRole(p.Role) {
		req.UserID = p.UserID
	}
	req.Title = strings.TrimSpace(req.Title)
	req.FYYear = strings.TrimSpace(req.FYYear)
	if req.Title == "" || req.FYYear == "" || req.UserID == uuid.Nil {
		services.Error(w, r, services.BadRequest("user_id, fy_year and title are required"))
		return
	}
	if req.Category == "" {
		req.Category = "performance"
	}
	if !goalCategories[req.Category] {
		services.Error(w, r, services.BadRequest("category must be performance, reward, appraisal or development"))
		return
	}
	if req.WeightagePct < 0 || req.WeightagePct > 100 {
		services.Error(w, r, services.BadRequest("weightage must be between 0 and 100"))
		return
	}
	var headID *uuid.UUID
	err := h.DB.QueryRow(r.Context(), `SELECT manager_id FROM users WHERE id=$1 AND workspace_id=client_workspace_id($2)`,
		req.UserID, p.OrgID).Scan(&headID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	status := "draft"
	if req.Submit {
		status = "pending_head"
	}
	var id uuid.UUID
	err = h.DB.QueryRow(r.Context(), `INSERT INTO user_goals
		(workspace_id, org_id, user_id, fy_year, title, description, category, target_value, unit, weightage_pct, status, head_id, created_by)
		VALUES (client_workspace_id($1), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
		p.OrgID, req.UserID, req.FYYear, req.Title, req.Description, req.Category, req.TargetValue, req.Unit,
		req.WeightagePct, status, headID, p.UserID).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Submit && headID != nil {
		h.notifyGoal(r, *headID, req.UserID, fmt.Sprintf("Goal awaiting your approval: %s", req.Title), "/goals")
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}

// PATCH /api/v1/goals/{id} — edit a draft/rejected goal; action=submit moves it
// to head approval.
func (h *Handler) UpdateGoal(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid id"))
		return
	}
	var existing struct {
		UserID uuid.UUID `json:"user_id"`
		Status string    `json:"status"`
		Title  string    `json:"title"`
	}
	err = h.DB.QueryRow(r.Context(), `SELECT user_id, status, title FROM user_goals
		WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`, id, p.OrgID).Scan(&existing.UserID, &existing.Status, &existing.Title)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Title        *string   `json:"title"`
		Description  *string   `json:"description"`
		Category     *string   `json:"category"`
		TargetValue  *float64  `json:"target_value"`
		Unit         *string   `json:"unit"`
		WeightagePct *float64  `json:"weightage_pct"`
		Action       string    `json:"action"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	manager := isManagerRole(p.Role)
	if !manager && existing.UserID != p.UserID {
		services.Error(w, r, services.Forbidden("you can only update your own goals"))
		return
	}
	if req.Action == "submit" {
		if existing.Status != "draft" && existing.Status != "rejected" {
			services.Error(w, r, services.BadRequest("only a draft or rejected goal can be submitted"))
			return
		}
		tag, err := h.DB.Exec(r.Context(), `UPDATE user_goals SET status='pending_head', updated_at=now()
			WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`, id, p.OrgID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if tag.RowsAffected() == 0 {
			services.Error(w, r, services.NotFound("goal not found"))
			return
		}
		var headID *uuid.UUID
		if err := h.DB.QueryRow(r.Context(), `SELECT head_id FROM user_goals WHERE id=$1`, id).Scan(&headID); err == nil && headID != nil {
			h.notifyGoal(r, *headID, existing.UserID, fmt.Sprintf("Goal awaiting your approval: %s", existing.Title), "/goals")
		}
		services.JSON(w, http.StatusOK, map[string]any{"updated": true, "status": "pending_head"})
		return
	}
	if req.Action != "" {
		services.Error(w, r, services.BadRequest("unknown action"))
		return
	}
	if existing.Status != "draft" && existing.Status != "rejected" {
		services.Error(w, r, services.BadRequest("only draft or rejected goals can be edited"))
		return
	}
	if req.Category != nil && !goalCategories[*req.Category] {
		services.Error(w, r, services.BadRequest("unknown category"))
		return
	}
	if req.WeightagePct != nil && (*req.WeightagePct < 0 || *req.WeightagePct > 100) {
		services.Error(w, r, services.BadRequest("weightage must be between 0 and 100"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE user_goals SET
		title=COALESCE($3,title), description=COALESCE($4,description), category=COALESCE($5,category),
		target_value=COALESCE($6,target_value), unit=COALESCE($7,unit), weightage_pct=COALESCE($8,weightage_pct),
		updated_at=now()
		WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`,
		id, p.OrgID, req.Title, req.Description, req.Category, req.TargetValue, req.Unit, req.WeightagePct)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("goal not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"updated": true})
}

// approveGoal shared by head and HR steps. The head must be the goal owner's
// manager (or any manager when no manager is mapped); HR must be hr_admin/super_admin.
func (h *Handler) approveGoal(w http.ResponseWriter, r *http.Request, step string) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid id"))
		return
	}
	var req struct {
		Approve bool   `json:"approve"`
		Comment string `json:"comment"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var existing struct {
		UserID uuid.UUID  `json:"user_id"`
		Status string     `json:"status"`
		Title  string     `json:"title"`
		HeadID *uuid.UUID `json:"head_id"`
	}
	err = h.DB.QueryRow(r.Context(), `SELECT user_id, status, title, head_id FROM user_goals
		WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`, id, p.OrgID).Scan(&existing.UserID, &existing.Status, &existing.Title, &existing.HeadID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if step == "head" {
		if existing.Status != "pending_head" {
			services.Error(w, r, services.BadRequest("goal is not awaiting head approval"))
			return
		}
		if !isManagerRole(p.Role) || (existing.HeadID != nil && *existing.HeadID != p.UserID && p.Role != services.RoleSuperAdmin && p.Role != services.RoleHRAdmin) {
			services.Error(w, r, services.Forbidden("only the goal owner's head can approve at this step"))
			return
		}
	} else {
		if existing.Status != "pending_hr" {
			services.Error(w, r, services.BadRequest("goal is not awaiting HR approval"))
			return
		}
		if p.Role != services.RoleHRAdmin && p.Role != services.RoleSuperAdmin {
			services.Error(w, r, services.Forbidden("only HR can approve at this step"))
			return
		}
	}
	var tag error
	var nextStatus string
	if req.Approve {
		if step == "head" {
			nextStatus = "pending_hr"
			_, tag = h.DB.Exec(r.Context(), `UPDATE user_goals SET status=$3, head_approved_at=now(), head_comment=$4, hr_id=$5, updated_at=now()
				WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`,
				id, p.OrgID, nextStatus, req.Comment, p.UserID)
		} else {
			nextStatus = "active"
			_, tag = h.DB.Exec(r.Context(), `UPDATE user_goals SET status=$3, hr_approved_at=now(), hr_comment=$4, updated_at=now()
				WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`,
				id, p.OrgID, nextStatus, req.Comment)
		}
	} else {
		nextStatus = "rejected"
		if step == "head" {
			_, tag = h.DB.Exec(r.Context(), `UPDATE user_goals SET status=$3, head_comment=$4, updated_at=now()
				WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`, id, p.OrgID, nextStatus, req.Comment)
		} else {
			_, tag = h.DB.Exec(r.Context(), `UPDATE user_goals SET status=$3, hr_comment=$4, updated_at=now()
				WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`, id, p.OrgID, nextStatus, req.Comment)
		}
	}
	if tag != nil {
		services.Error(w, r, tag)
		return
	}
	// Notify the goal owner of the decision.
	decision := "rejected"
	if req.Approve {
		decision = "approved"
	}
	h.notifyGoal(r, existing.UserID, existing.UserID,
		fmt.Sprintf("Your goal was %s by %s: %s", decision, map[string]string{"head": "your head", "hr": "HR"}[step], existing.Title), "/goals")
	services.JSON(w, http.StatusOK, map[string]any{"updated": true, "status": nextStatus})
}

func (h *Handler) ApproveGoalHead(w http.ResponseWriter, r *http.Request) { h.approveGoal(w, r, "head") }
func (h *Handler) ApproveGoalHR(w http.ResponseWriter, r *http.Request)   { h.approveGoal(w, r, "hr") }

// PUT /api/v1/goals/{id}/reviews/{quarter} — set marks + comments for a quarter.
func (h *Handler) UpsertGoalReview(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid id"))
		return
	}
	quarter := 0
	if _, err := fmt.Sscanf(services.IDFromPath(r, "quarter"), "%d", &quarter); err != nil || quarter < 1 || quarter > 4 {
		services.Error(w, r, services.BadRequest("quarter must be 1-4"))
		return
	}
	var req struct {
		Marks    float64 `json:"marks"`
		Comments string  `json:"comments"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Marks < 0 || req.Marks > 100 {
		services.Error(w, r, services.BadRequest("marks must be between 0 and 100"))
		return
	}
	var owner uuid.UUID
	var status string
	err = h.DB.QueryRow(r.Context(), `SELECT user_id, status FROM user_goals
		WHERE id=$1 AND is_active AND workspace_id=client_workspace_id($2)`, id, p.OrgID).Scan(&owner, &status)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !isManagerRole(p.Role) && p.UserID != owner {
		services.Error(w, r, services.Forbidden("only managers or the goal owner can record a review"))
		return
	}
	var rid uuid.UUID
	err = h.DB.QueryRow(r.Context(), `INSERT INTO goal_reviews (goal_id, quarter, marks, comments, reviewed_by)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (goal_id, quarter) DO UPDATE SET marks=$3, comments=$4, reviewed_by=$5, created_at=now()
		RETURNING id`, id, quarter, req.Marks, req.Comments, p.UserID).Scan(&rid)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"id": rid})
}

// ---- PLR -------------------------------------------------------------------

type plrEntryRow struct {
	ID              uuid.UUID `json:"id"`
	UserID          uuid.UUID `json:"user_id"`
	UserName        string    `json:"user_name"`
	ReviewScore     *float64  `json:"review_score"`
	GoalsCount      int       `json:"goals_count"`
	PLRPercent      float64   `json:"plr_percent"`
	CurrentGross    float64   `json:"current_gross"`
	IncrementAmount float64   `json:"increment_amount"`
	RevisedGross    float64   `json:"revised_gross"`
	Remarks         string    `json:"remarks"`
}

// GET /api/v1/plr?fy_year=
func (h *Handler) ListPLR(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	fy := r.URL.Query().Get("fy_year")
	where := `c.workspace_id = client_workspace_id($1)`
	args := []any{p.OrgID}
	if fy != "" {
		where += " AND c.fy_year = $2"
		args = append(args, fy)
	}
	rows, err := h.DB.Query(r.Context(), `SELECT c.id, c.fy_year, c.name, c.status, c.created_at
		FROM plr_cycles c WHERE `+where+` ORDER BY c.fy_year DESC`, args...)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	type cycleRow struct {
		ID        uuid.UUID     `json:"id"`
		FYYear    string        `json:"fy_year"`
		Name      string        `json:"name"`
		Status    string        `json:"status"`
		CreatedAt time.Time     `json:"created_at"`
		Entries   []plrEntryRow `json:"entries"`
	}
	cycles := []cycleRow{}
	for rows.Next() {
		var c cycleRow
		if err := rows.Scan(&c.ID, &c.FYYear, &c.Name, &c.Status, &c.CreatedAt); err != nil {
			services.Error(w, r, err)
			return
		}
		c.Entries = []plrEntryRow{}
		er, err := h.DB.Query(r.Context(), `SELECT e.id, e.user_id, COALESCE(u.name, u.email, ''), e.review_score,
			e.goals_count, e.plr_percent, e.current_gross, e.increment_amount, e.revised_gross, COALESCE(e.remarks,'')
			FROM plr_entries e JOIN users u ON u.id = e.user_id WHERE e.cycle_id=$1 ORDER BY u.name`, c.ID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		for er.Next() {
			var e plrEntryRow
			if err := er.Scan(&e.ID, &e.UserID, &e.UserName, &e.ReviewScore, &e.GoalsCount, &e.PLRPercent,
				&e.CurrentGross, &e.IncrementAmount, &e.RevisedGross, &e.Remarks); err != nil {
				services.Error(w, r, err)
				return
			}
			c.Entries = append(c.Entries, e)
		}
		er.Close()
		cycles = append(cycles, c)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": cycles})
}

// POST /api/v1/plr/generate {fy_year, plr_percent?} — build (or refresh) the
// PLR cycle: average quarterly review marks per user → reward % → increment on
// current gross salary. plr_percent defaults to the review score itself.
func (h *Handler) GeneratePLR(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if p.Role != services.RoleHRAdmin && p.Role != services.RoleSuperAdmin && p.Role != services.RoleMD {
		services.Error(w, r, services.Forbidden("only HR can generate PLR"))
		return
	}
	var req struct {
		FYYear      string  `json:"fy_year"`
		PLRPercent  *float64 `json:"plr_percent"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.FYYear = strings.TrimSpace(req.FYYear)
	if req.FYYear == "" {
		services.Error(w, r, services.BadRequest("fy_year is required"))
		return
	}
	var cycleID uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO plr_cycles (workspace_id, fy_year, name, created_by)
		VALUES (client_workspace_id($1), $2, $3, $4)
		ON CONFLICT (workspace_id, fy_year) DO UPDATE SET name=EXCLUDED.name
		RETURNING id`, p.OrgID, req.FYYear, fmt.Sprintf("PLR %s", req.FYYear), p.UserID).Scan(&cycleID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	// Per-user average review marks across active goals of the FY.
	rows, err := h.DB.Query(r.Context(), `SELECT g.user_id,
		AVG(r.marks)::numeric(5,2) AS score,
		COUNT(DISTINCT g.id) AS goals
		FROM user_goals g
		JOIN goal_reviews r ON r.goal_id = g.id
		WHERE g.is_active AND g.status='active' AND g.fy_year=$1
		  AND g.workspace_id = client_workspace_id($2)
		GROUP BY g.user_id`, req.FYYear, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	type calc struct {
		score float64
		goals int
	}
	users := []uuid.UUID{}
	scores := map[uuid.UUID]calc{}
	for rows.Next() {
		var uid uuid.UUID
		var c calc
		if err := rows.Scan(&uid, &c.score, &c.goals); err != nil {
			services.Error(w, r, err)
			return
		}
		users = append(users, uid)
		scores[uid] = c
	}
	rows.Close()
	entries := []plrEntryRow{}
	for _, uid := range users {
		c := scores[uid]
		pct := c.score
		if req.PLRPercent != nil {
			pct = *req.PLRPercent
		}
		var gross float64
		_ = h.DB.QueryRow(r.Context(), `SELECT COALESCE((s.basic+s.hra+s.conveyance+s.medical+s.special),0)
			FROM salary_structures s WHERE s.user_id=$1 AND s.is_active ORDER BY s.effective_from DESC LIMIT 1`, uid).Scan(&gross)
		increment := gross * pct / 100
		var e plrEntryRow
		err := h.DB.QueryRow(r.Context(), `INSERT INTO plr_entries (cycle_id, user_id, review_score, goals_count, plr_percent, current_gross, increment_amount, revised_gross, remarks)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (cycle_id, user_id) DO UPDATE SET review_score=$3, goals_count=$4, plr_percent=$5,
				current_gross=$6, increment_amount=$7, revised_gross=$8, remarks=$9, created_at=now()
			RETURNING id`,
			cycleID, uid, c.score, c.goals, pct, gross, increment, gross+increment,
			fmt.Sprintf("Auto-generated from %d goal(s), average quarterly review score %.1f.", c.goals, c.score)).Scan(&e.ID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		e.UserID = uid
		e.ReviewScore = &c.score
		e.GoalsCount = c.goals
		e.PLRPercent = pct
		e.CurrentGross = gross
		e.IncrementAmount = increment
		e.RevisedGross = gross + increment
		_ = h.DB.QueryRow(r.Context(), `SELECT COALESCE(name, email, '') FROM users WHERE id=$1`, uid).Scan(&e.UserName)
		entries = append(entries, e)
	}
	services.JSON(w, http.StatusOK, map[string]any{"cycle_id": cycleID, "fy_year": req.FYYear, "entries": entries})
}

// notifyGoal raises an in-app notification for a goal event.
func (h *Handler) notifyGoal(r *http.Request, userID, actor uuid.UUID, title, link string) {
	if userID == uuid.Nil || userID == actor {
		return
	}
	p, _ := services.FromContext(r.Context())
	_, _ = h.DB.Exec(r.Context(), `INSERT INTO notifications(org_id,user_id,kind,title,body,link)
		VALUES ($1,$2,'task',$3,'Open Goals & Appraisal for details.',$4)`, p.OrgID, userID, title, link)
}

// GoalSummaryRow is one user's goal/review rollup for a financial year.
type GoalSummaryRow struct {
	UserID       uuid.UUID `json:"user_id"`
	UserName     string    `json:"user_name"`
	GoalsTotal   int       `json:"goals_total"`
	GoalsActive  int       `json:"goals_active"`
	AvgScore     *float64  `json:"avg_score"`
	QuarterMarks [4]*float64 `json:"quarter_marks"`
}

// GET /api/v1/goals/summary?fy_year= — compact per-user rollup used by the
// main dashboard widget. Managers see the whole team; others see only
// themselves.
func (h *Handler) GoalSummary(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	fy := strings.TrimSpace(r.URL.Query().Get("fy_year"))
	if fy == "" {
		services.Error(w, r, services.BadRequest("fy_year is required"))
		return
	}
	where := `g.is_active AND g.fy_year=$2 AND g.workspace_id = client_workspace_id($1)`
	args := []any{p.OrgID, fy}
	if !isManagerRole(p.Role) {
		where += " AND g.user_id=$3"
		args = append(args, p.UserID)
	}
	rows, err := h.DB.Query(r.Context(), `SELECT g.user_id, COALESCE(u.name,u.email,''),
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE g.status='active') AS active,
			(SELECT AVG(r.marks) FROM goal_reviews r JOIN user_goals g2 ON g2.id=r.goal_id
				WHERE g2.user_id=g.user_id AND g2.fy_year=$2 AND g2.is_active AND g2.status='active'),
			(SELECT AVG(r.marks) FROM goal_reviews r JOIN user_goals g2 ON g2.id=r.goal_id
				WHERE g2.user_id=g.user_id AND g2.fy_year=$2 AND g2.is_active AND g2.status='active' AND r.quarter=1),
			(SELECT AVG(r.marks) FROM goal_reviews r JOIN user_goals g2 ON g2.id=r.goal_id
				WHERE g2.user_id=g.user_id AND g2.fy_year=$2 AND g2.is_active AND g2.status='active' AND r.quarter=2),
			(SELECT AVG(r.marks) FROM goal_reviews r JOIN user_goals g2 ON g2.id=r.goal_id
				WHERE g2.user_id=g.user_id AND g2.fy_year=$2 AND g2.is_active AND g2.status='active' AND r.quarter=3),
			(SELECT AVG(r.marks) FROM goal_reviews r JOIN user_goals g2 ON g2.id=r.goal_id
				WHERE g2.user_id=g.user_id AND g2.fy_year=$2 AND g2.is_active AND g2.status='active' AND r.quarter=4)
		FROM user_goals g JOIN users u ON u.id=g.user_id
		WHERE `+where+` GROUP BY g.user_id, u.name, u.email ORDER BY u.name`, args...)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	items := []GoalSummaryRow{}
	for rows.Next() {
		var s GoalSummaryRow
		var avg, q1, q2, q3, q4 *float64
		if err := rows.Scan(&s.UserID, &s.UserName, &s.GoalsTotal, &s.GoalsActive, &avg, &q1, &q2, &q3, &q4); err != nil {
			services.Error(w, r, err)
			return
		}
		s.AvgScore = avg
		s.QuarterMarks = [4]*float64{q1, q2, q3, q4}
		items = append(items, s)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": items})
}
