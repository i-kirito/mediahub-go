package ops

import (
	"context"
	"net/http"
	"strings"
)

// Binding115OverviewRow matches each item in GET /api/manage/115-binding/overview
// consumed by static/js/users.js and the 115-binding UI helper script.
type Binding115OverviewRow struct {
	EmbyID              string  `json:"emby_id"`
	UserID              string  `json:"user_id"`
	Username            string  `json:"username"`
	Bound               bool    `json:"bound"`
	BindingMode         string  `json:"binding_mode"`
	RequirePersonal115  bool    `json:"require_personal_115"`
	UserName115         *string `json:"115_user_name"`
	PersonalAccountName *string `json:"personal_account_name"`
	AssignedAccountName *string `json:"assigned_account_name"`
	AuthMode            *string `json:"auth_mode"`
	CID                 *string `json:"cid"`
	SID                 *string `json:"sid"`
	HasCID              bool    `json:"has_cid"`
	HasSID              bool    `json:"has_sid"`
	ClientLabel         *string `json:"client_label"`
	AccountStatus       string  `json:"account_status"`
	AccountOK           *bool   `json:"account_ok"`
	IsPlaceholder       bool    `json:"is_placeholder"`
	Exempt              bool    `json:"exempt"`
	GateState           string  `json:"gate_state"`
}

// Binding115OverviewSummary holds aggregated counts for GET /api/manage/115-binding/overview.
type Binding115OverviewSummary struct {
	Total   int `json:"total"`
	Bound   int `json:"bound"`
	Unbound int `json:"unbound"`
	Exempt  int `json:"exempt"`
	Blocked int `json:"blocked"`
}

// Manage115OverviewResponse is returned by GET /api/manage/115-binding/overview.
type Manage115OverviewResponse struct {
	Status    string                    `json:"status"`
	Data      []Binding115OverviewRow   `json:"data"`
	Summary   Binding115OverviewSummary `json:"summary"`
	Warnings  []string                  `json:"warnings,omitempty"`
	CheckedAt string                    `json:"checked_at"`
}

// GetManage115Overview builds the per-user 115 binding overview list for admin user management.
func (s *Service) GetManage115Overview(ctx context.Context) (Manage115OverviewResponse, error) {
	now := s.now().UTC()
	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return Manage115OverviewResponse{}, err
	}
	merged, warnings, err := s.collectMergedUsers(ctx, cfg, now)
	if err != nil {
		return Manage115OverviewResponse{}, err
	}

	rows := make([]Binding115OverviewRow, 0, len(merged))
	summary := Binding115OverviewSummary{Total: len(merged)}

	for _, u := range merged {
		if u.Bound {
			summary.Bound++
		} else {
			summary.Unbound++
		}
		if u.Exempt {
			summary.Exempt++
		}
		if u.Blocked {
			summary.Blocked++
		}

		var masked115 *string
		var personalNamePtr *string
		var assignedNamePtr *string
		var authModePtr *string
		var cidPtr *string
		var sidPtr *string
		hasCID := false
		accountStatus := "unbound"
		var accountOK *bool

		if pName := strings.TrimSpace(u.PersonalAccountName); pName != "" {
			personalNamePtr = &pName
		}
		if aName := strings.TrimSpace(u.AssignedAccountName); aName != "" {
			assignedNamePtr = &aName
		}
		if aMode := strings.TrimSpace(u.AuthMode); aMode != "" {
			authModePtr = &aMode
		}

		if u.Bound {
			accountStatus = "bound"
			okVal := true
			accountOK = &okVal
			if masked := mask115Identity(u.UID115); masked != "" {
				masked115 = &masked
			}
			if cid := strings.TrimSpace(u.CID); cid != "" {
				cidCopy := cid
				sidCopy := cid
				cidPtr = &cidCopy
				sidPtr = &sidCopy
				hasCID = true
			}
		} else if strings.EqualFold(strings.TrimSpace(u.AccountStatus), "expired") {
			accountStatus = "expired"
			okVal := false
			accountOK = &okVal
		} else if strings.EqualFold(strings.TrimSpace(u.AccountStatus), "pending") {
			accountStatus = "pending"
			okVal := false
			accountOK = &okVal
		} else if u.Exempt {
			accountStatus = "exempt"
		}

		rows = append(rows, Binding115OverviewRow{
			EmbyID:              u.UserID,
			UserID:              u.UserID,
			Username:            u.Username,
			Bound:               u.Bound,
			BindingMode:         strings.TrimSpace(u.BindingMode),
			RequirePersonal115:  u.RequirePersonal115,
			UserName115:         masked115,
			PersonalAccountName: personalNamePtr,
			AssignedAccountName: assignedNamePtr,
			AuthMode:            authModePtr,
			CID:                 cidPtr,
			SID:                 sidPtr,
			HasCID:              hasCID,
			HasSID:              hasCID,
			ClientLabel:         nil,
			AccountStatus:       accountStatus,
			AccountOK:           accountOK,
			IsPlaceholder:       false,
			Exempt:              u.Exempt,
			GateState:           u.GateState,
		})
	}

	return Manage115OverviewResponse{
		Status:    "success",
		Data:      rows,
		Summary:   summary,
		Warnings:  warnings,
		CheckedAt: now.Format(SQLiteTimeLayout),
	}, nil
}

func (s *Service) handleManage115Overview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	resp, err := s.GetManage115Overview(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func mask115Identity(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	n := len(runes)
	if n <= 2 {
		return string(runes[0]) + "*"
	}
	if n <= 5 {
		return string(runes[0]) + "***" + string(runes[n-1])
	}
	return string(runes[:2]) + "***" + string(runes[n-2:])
}

// user115BindingUIScript is served at GET /api/user/115-binding/ui.js for /request (and admin users compat).
const user115BindingUIScript = `(function () {
  "use strict";
  if (window.__ep115UiLoaded) return;
  window.__ep115UiLoaded = true;

  var USER_STATUS_URL = "/api/user/115-binding/status";
  var USER_REMINDER_URL = "/api/user/115-binding/login-reminder";
  var OVERVIEW_URL = "/api/manage/115-binding/overview";

  var overviewState = {
    loaded: false,
    loading: false,
    error: "",
    map: {}
  };

  function safeText(v) {
    return v == null ? "" : String(v).trim();
  }

  function escapeHtml(v) {
    return safeText(v).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;" }[c] || c;
    });
  }

  function overviewReady() {
    return !!(overviewState.loaded && !overviewState.error);
  }

  function isUnboundUser(userId) {
    if (!overviewReady()) return false;
    var id = safeText(userId);
    if (!id) return false;
    var row = overviewState.map[id] || null;
    return !row || row.bound !== true;
  }

  window.__ep115BindingOverviewReady = overviewReady;
  window.__ep115BindingOverviewError = function () {
    return safeText(overviewState.error);
  };
  window.__ep115IsUnboundUser = isUnboundUser;

  async function loadAdminOverview() {
    if (overviewState.loading) return;
    overviewState.loading = true;
    try {
      var res = await fetch(OVERVIEW_URL, { credentials: "same-origin", cache: "no-store" });
      if (!res.ok) throw new Error("HTTP " + res.status);
      var json = await res.json();
      if (!json || json.status !== "success" || !Array.isArray(json.data)) {
        throw new Error((json && json.message) || "invalid overview");
      }
      var nextMap = {};
      json.data.forEach(function (row) {
        var id = safeText(row && (row.emby_id || row.user_id));
        if (id) nextMap[id] = row;
      });
      overviewState.map = nextMap;
      overviewState.loaded = true;
      overviewState.error = "";
      if (typeof window.renderUsers === "function") {
        try { window.renderUsers(); } catch (_) {}
      }
      window.dispatchEvent(new CustomEvent("ep115-binding-overview-updated"));
    } catch (err) {
      overviewState.error = safeText(err && err.message) || "overview_error";
      overviewState.loaded = false;
    } finally {
      overviewState.loading = false;
    }
  }

  async function fetchUserBindingStatus() {
    try {
      var res = await fetch(USER_STATUS_URL, { credentials: "same-origin", cache: "no-store" });
      if (!res.ok) return null;
      var json = await res.json();
      return json && json.status === "success" ? json : null;
    } catch (_) {
      return null;
    }
  }

  async function fetchUserLoginReminder() {
    try {
      var res = await fetch(USER_REMINDER_URL, { credentials: "same-origin", cache: "no-store" });
      if (!res.ok) return null;
      var json = await res.json();
      return json && json.status === "success" ? json : null;
    } catch (_) {
      return null;
    }
  }

  function closeModal() {
    var el = document.getElementById("ep115-profile-binding");
    if (el && el.parentNode) el.parentNode.removeChild(el);
    var toggle = document.getElementById("ep115-profile-toggle");
    if (toggle) toggle.setAttribute("aria-expanded", "false");
  }

  function renderStatusModal(statusData, reminderData) {
    closeModal();
    var bound = !!(statusData && statusData.bound);
    var exempt = !!(statusData && statusData.exempt);
    var stateText = bound ? "已绑定 115 账号" : (exempt ? "管理员豁免" : "尚未绑定 115 账号");
    var badgeColor = bound ? "#10b981" : (exempt ? "#6366f1" : "#f59e0b");
    var detailText = bound
      ? ("115 UID: " + escapeHtml(statusData.uid_115 || "已绑定"))
      : escapeHtml((reminderData && reminderData.message) || "请按管理员引导完成 115 账号绑定以保障正常观影。");

    var overlay = document.createElement("div");
    overlay.id = "ep115-profile-binding";
    overlay.setAttribute("role", "dialog");
    overlay.setAttribute("aria-modal", "true");
    overlay.style.cssText = "position:fixed;inset:0;z-index:9999;background:rgba(0,0,0,0.55);display:flex;align-items:center;justify-content:center;padding:16px;";
    overlay.innerHTML =
      '<div style="background:#1c1c1e;color:#f5f5f7;border:1px solid rgba(255,255,255,0.12);border-radius:16px;max-width:380px;width:100%;padding:20px;box-shadow:0 20px 50px rgba(0,0,0,0.45);font-family:system-ui,-apple-system,sans-serif;">' +
        '<div style="display:flex;align-items:center;justify-content:space-between;margin-bottom:12px;">' +
          '<strong style="font-size:15px;">115 账号绑定状态</strong>' +
          '<button type="button" data-ep115-close="1" style="background:none;border:none;color:#a1a1aa;font-size:18px;cursor:pointer;">&times;</button>' +
        '</div>' +
        '<div style="display:inline-block;padding:4px 10px;border-radius:999px;font-size:12px;font-weight:700;background:' + badgeColor + '22;color:' + badgeColor + ';margin-bottom:10px;">' + stateText + '</div>' +
        '<p style="font-size:13px;line-height:1.5;color:#d4d4d8;margin:0 0 16px;">' + detailText + '</p>' +
        '<div style="display:flex;justify-content:flex-end;">' +
          '<button type="button" data-ep115-close="1" style="padding:7px 14px;border-radius:10px;border:none;background:#6366f1;color:#fff;font-size:12px;font-weight:700;cursor:pointer;">知道了</button>' +
        '</div>' +
      '</div>';

    overlay.addEventListener("click", function (ev) {
      if (ev.target === overlay || (ev.target && ev.target.getAttribute("data-ep115-close") === "1")) {
        closeModal();
      }
    });
    document.body.appendChild(overlay);
    var toggle = document.getElementById("ep115-profile-toggle");
    if (toggle) toggle.setAttribute("aria-expanded", "true");
  }

  window.__ep115FetchStatus = fetchUserBindingStatus;
  window.__ep115Open115Binding = async function (ev) {
    if (ev && typeof ev.preventDefault === "function") ev.preventDefault();
    var statusData = await fetchUserBindingStatus();
    var reminderData = await fetchUserLoginReminder();
    renderStatusModal(statusData, reminderData);
  };

  function boot() {
    if (document.getElementById("stat-unbound115")) {
      loadAdminOverview();
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", boot);
  } else {
    boot();
  }
})();
`

func (s *Service) handleUser115UIJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(user115BindingUIScript))
}
