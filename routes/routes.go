// Package routes — routes.go: payroll service endpoint registrations.
package routes

import (
	"net/http"

	"payroll/handler"
	"payroll/services"
)

// New builds the HTTP mux with all payroll routes wired.
func New(h *handler.Handler, jwtm *services.Manager) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", Health("payroll"))
	mux.HandleFunc("GET /openapi.yaml", OpenAPI)

	authed := func(next http.Handler) http.Handler {
		return Authn(jwtm)(RequireFeature(h.DB, "payroll")(next))
	}
	hr := RequireRole(services.RoleHRAdmin, services.RoleManager)
	goalsAuthed := func(next http.Handler) http.Handler { return Authn(jwtm)(next) }

	mux.Handle("GET /api/v1/goals", goalsAuthed(http.HandlerFunc(h.ListGoals)))
	mux.Handle("POST /api/v1/goals", goalsAuthed(http.HandlerFunc(h.CreateGoal)))
	mux.Handle("GET /api/v1/goals/{id}", goalsAuthed(http.HandlerFunc(h.GetGoal)))
	mux.Handle("PATCH /api/v1/goals/{id}", goalsAuthed(http.HandlerFunc(h.UpdateGoal)))
	mux.Handle("POST /api/v1/goals/{id}/head-approve", goalsAuthed(http.HandlerFunc(h.ApproveGoalHead)))
	mux.Handle("POST /api/v1/goals/{id}/hr-approve", goalsAuthed(http.HandlerFunc(h.ApproveGoalHR)))
	mux.Handle("PUT /api/v1/goals/{id}/reviews/{quarter}", goalsAuthed(http.HandlerFunc(h.UpsertGoalReview)))
	mux.Handle("GET /api/v1/goals/summary", goalsAuthed(http.HandlerFunc(h.GoalSummary)))
	mux.Handle("GET /api/v1/plr", goalsAuthed(http.HandlerFunc(h.ListPLR)))
	mux.Handle("POST /api/v1/plr/generate", goalsAuthed(http.HandlerFunc(h.GeneratePLR)))

	mux.Handle("GET /api/v1/payroll/structures", authed(http.HandlerFunc(h.ListStructures)))
	mux.Handle("PUT /api/v1/payroll/structures", authed(hr(http.HandlerFunc(h.UpsertStructure))))
	mux.Handle("POST /api/v1/payroll/payslips/generate", authed(hr(http.HandlerFunc(h.GeneratePayslips))))
	mux.Handle("GET /api/v1/payroll/payslips", authed(http.HandlerFunc(h.ListPayslips)))
	mux.Handle("GET /api/v1/payroll/payslips/export", authed(hr(http.HandlerFunc(h.ExportPayslips))))
	mux.Handle("GET /api/v1/payroll/payslips/{id}", authed(http.HandlerFunc(h.GetPayslip)))
	mux.Handle("POST /api/v1/payroll/payslips/{id}/finalize", authed(hr(http.HandlerFunc(h.FinalizePayslip))))

	return Chain(mux, Logger, CORS)
}
