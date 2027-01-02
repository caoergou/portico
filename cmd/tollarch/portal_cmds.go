package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type displayCurrencySetting struct {
	Display string             `json:"display"`
	Rates   map[string]float64 `json:"rates"`
}

func normalizeCurrencySetting(in *displayCurrencySetting) displayCurrencySetting {
	if in == nil || len(in.Display) != 3 {
		return displayCurrencySetting{Display: "USD", Rates: map[string]float64{}}
	}
	for _, r := range in.Display {
		if r < 'A' || r > 'Z' {
			return displayCurrencySetting{Display: "USD", Rates: map[string]float64{}}
		}
	}
	rates := make(map[string]float64, len(in.Rates))
	for k, v := range in.Rates {
		if len(k) == 3 && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			rates[k] = v
		}
	}
	if in.Display != "USD" && rates[in.Display] <= 0 {
		return displayCurrencySetting{Display: "USD", Rates: rates}
	}
	return displayCurrencySetting{Display: in.Display, Rates: rates}
}

func (s displayCurrencySetting) usdPer(code string) float64 {
	if code == "USD" {
		return 1
	}
	return s.Rates[code]
}

// inDisplay mirrors web/src/lib/currency.ts: converts amounts whose currency
// has a configured rate into s.Display, leaving unrated currencies untouched.
func (s displayCurrencySetting) inDisplay(cost map[string]float64) map[string]float64 {
	to := s.usdPer(s.Display)
	out := make(map[string]float64, len(cost))
	for code, val := range cost {
		from := s.usdPer(code)
		target := code
		if from > 0 && to > 0 {
			target = s.Display
		}
		if target == code {
			out[target] += val
		} else {
			out[target] += (val * from) / to
		}
	}
	return out
}

func (s displayCurrencySetting) convertSingle(val float64, fromCode string) (float64, string) {
	to := s.usdPer(s.Display)
	from := s.usdPer(fromCode)
	if from > 0 && to > 0 {
		return (val * from) / to, s.Display
	}
	return val, fromCode
}

func formatMoney(val float64, code string) string {
	if val > 0 && val < 0.01 {
		if code == "USD" {
			return "< $0.01"
		}
		return "< 0.01 " + code
	}
	neg := val < 0
	if neg {
		val = -val
	}
	formatted := formatTwoDecimalsWithCommas(val)
	if neg {
		formatted = "-" + formatted
	}
	if code == "USD" {
		return "$" + formatted
	}
	return formatted + " " + code
}

func formatTwoDecimalsWithCommas(val float64) string {
	raw := strconv.FormatFloat(val, 'f', 2, 64)
	intPart, decPart, _ := strings.Cut(raw, ".")
	if len(intPart) <= 3 {
		return raw
	}
	var b strings.Builder
	rem := len(intPart) % 3
	if rem > 0 {
		b.WriteString(intPart[:rem])
		if len(intPart) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(intPart); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(intPart[i : i+3])
	}
	b.WriteByte('.')
	b.WriteString(decPart)
	return b.String()
}

func (s displayCurrencySetting) formatAmounts(cost map[string]float64, unpriced, pending int, none string) string {
	shown := s.inDisplay(cost)
	codes := make([]string, 0, len(shown))
	for c, v := range shown {
		if v > 0 || len(shown) == 1 {
			codes = append(codes, c)
		}
	}
	sort.Slice(codes, func(i, j int) bool {
		if (codes[i] == s.Display) != (codes[j] == s.Display) {
			return codes[i] == s.Display
		}
		return codes[i] < codes[j]
	})
	var parts []string
	for _, c := range codes {
		if shown[c] > 0 {
			parts = append(parts, formatMoney(shown[c], c))
		}
	}
	if unpriced > 0 {
		parts = append(parts, fmt.Sprintf("%d unpriced", unpriced))
	}
	if pending > 0 {
		parts = append(parts, fmt.Sprintf("%d not settled yet", pending))
	}
	if len(parts) == 0 {
		return none
	}
	return strings.Join(parts, " + ")
}

type portalMePayload struct {
	Principal struct {
		User   string   `json:"user"`
		Name   string   `json:"name"`
		Email  string   `json:"email"`
		Groups []string `json:"groups"`
	} `json:"principal"`
	PublicURL     string                  `json:"public_url"`
	ShowProviders bool                    `json:"show_providers"`
	Currency      *displayCurrencySetting `json:"currency"`
}

type portalLimitRow struct {
	Layer            string    `json:"layer"`
	Period           string    `json:"period"`
	Currency         string    `json:"currency"`
	Limit            int64     `json:"limit"`
	Spent            *int64    `json:"spent"`
	Held             *int64    `json:"held"`
	Remaining        *int64    `json:"remaining"`
	UnpricedRequests int       `json:"unpriced_requests"`
	LowerBound       *bool     `json:"used_is_lower_bound"` // missing at an earlier gateway
	ResetsAt         time.Time `json:"resets_at"`
	Label            string    `json:"label,omitempty"`
}

// paused reports an amount of zero, which refuses every request until an
// administrator resumes spending. The limit of a key has no pause.
func (r portalLimitRow) paused() bool { return r.Limit == 0 && r.Layer != "key" }

type portalLimitsPayload struct {
	Limits []portalLimitRow `json:"limits"`
}

type portalModelPriceDTO struct {
	Currency string   `json:"currency"`
	Input    *float64 `json:"input"`
	Output   *float64 `json:"output"`
}

type portalModelDTO struct {
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	ModelType       string               `json:"model_type,omitempty"`
	Availability    string               `json:"availability"`
	CooldownUntil   *time.Time           `json:"cooldown_until,omitempty"`
	ClientProtocols []string             `json:"client_protocols,omitempty"`
	ClaudeCode      bool                 `json:"claude_code,omitempty"`
	CodexWebSearch  bool                 `json:"codex_web_search,omitempty"`
	FixedName       bool                 `json:"fixed_name,omitempty"`
	Price           *portalModelPriceDTO `json:"price"`
}

type portalModelsPayload struct {
	Models []portalModelDTO `json:"models"`
}

type portalSlotsPayload struct {
	Slots []struct {
		Name string `json:"name"`
	} `json:"slots"`
}

type portalDailyPayload struct {
	ByCapability []struct {
		Capability      string             `json:"capability"`
		Calls           int                `json:"calls"`
		Cost            map[string]float64 `json:"cost"`
		PendingCostRows int                `json:"pending_cost_rows"`
		UnpricedRows    int                `json:"unpriced_rows"`
	} `json:"by_capability"`
	SlotNames []string `json:"slot_names"`
}

type portalUsagePayload struct {
	Recent []struct {
		Time           time.Time          `json:"time"`
		RequestID      string             `json:"request_id"`
		Client         string             `json:"client"`
		Capability     string             `json:"capability"`
		RequestedModel string             `json:"requested_model"`
		IsSlot         bool               `json:"is_slot"`
		Status         string             `json:"status"`
		LatencyMS      int64              `json:"latency_ms"`
		Cost           map[string]float64 `json:"cost"`
		CostPending    bool               `json:"cost_pending"`
		Charge         string             `json:"charge"`
	} `json:"recent"`
}

func requireStoredCredentials(homeDir string) (*storedCredentials, error) {
	cred, err := loadCredentials(homeDir)
	if err != nil {
		return nil, err
	}
	if cred == nil {
		return nil, setupError{msg: "Not signed in. Run 'tollarch login' first."}
	}
	return cred, nil
}

func portalGetJSON(base, key, path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return setupError{msg: "Could not reach Tollarch. Check the gateway URL."}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	res, err := newHTTPClient(15 * time.Second).Do(req)
	if err != nil {
		return setupError{msg: "Could not reach Tollarch at " + base + ". Check your network."}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return setupError{msg: "Your saved key was rejected (HTTP 401). Run 'tollarch login' to sign in again."}
	}
	if res.StatusCode == http.StatusForbidden {
		return setupError{msg: "Access refused by gateway (HTTP 403). Check your account status or key permissions."}
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return setupError{msg: fmt.Sprintf("Gateway returned redirect (HTTP %d); redirects are refused.", res.StatusCode)}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return setupError{msg: fmt.Sprintf("Gateway request %s failed (HTTP %d).", path, res.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2*1024*1024))
	if err != nil {
		return setupError{msg: "Could not read response from Tollarch."}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return setupError{msg: "Tollarch returned an unexpected response format."}
	}
	return nil
}

func portalPeriodLabel(period string) string {
	switch period {
	case "daily":
		return "Daily limit"
	case "weekly":
		return "Weekly limit"
	case "monthly":
		return "Monthly limit"
	case "total":
		return "Total key limit"
	default:
		return period
	}
}

func portalLayerLabel(layer, label string) string {
	clean := strings.TrimSpace(label)
	switch layer {
	case "person":
		return "Personal"
	case "key":
		if clean != "" {
			return "Personal key · " + clean
		}
		return "Personal key"
	case "everyone":
		return "Default for everyone"
	case "group":
		if clean != "" {
			return "From group · " + clean
		}
		return "From group"
	case "group_pool":
		if clean != "" {
			return "Shared group limit · " + clean
		}
		return "Shared group limit"
	case "organization", "org":
		return "Organization"
	default:
		if clean != "" {
			return clean
		}
		return layer
	}
}

func portalAvailabilityLabel(avail string) string {
	switch avail {
	case "ready":
		return "Available"
	case "cooldown":
		return "Paused"
	default:
		return "Unavailable"
	}
}

func portalUsageStatusLabel(status string) string {
	switch status {
	case "ok":
		return "Succeeded"
	case "denied":
		return "Denied"
	case "error":
		return "Failed"
	default:
		return "Unknown"
	}
}

func runStatusCommand(args []string, homeDir string, stdout io.Writer) error {
	fs := flag.NewFlagSet("tollarch status", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	if err := fs.Parse(normalizeFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tollarch status")
			return nil
		}
		return setupError{msg: strings.TrimSpace(buf.String())}
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Usage: tollarch status"}
	}
	cred, err := requireStoredCredentials(homeDir)
	if err != nil {
		return err
	}

	var me portalMePayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/me", &me); err != nil {
		return err
	}
	var lims portalLimitsPayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/me/limits", &lims); err != nil {
		return err
	}
	cur := normalizeCurrencySetting(me.Currency)

	account := me.Principal.User
	if me.Principal.Name != "" && me.Principal.Name != me.Principal.User {
		account = fmt.Sprintf("%s (%s)", me.Principal.Name, me.Principal.User)
	}
	fmt.Fprintf(stdout, "Account: %s\n", account)
	if len(me.Principal.Groups) > 0 {
		fmt.Fprintf(stdout, "Groups: %s\n", strings.Join(me.Principal.Groups, ", "))
	}
	fmt.Fprintf(stdout, "Gateway: %s\n", cred.GatewayURL)
	defModel := cred.DefaultModel
	if defModel == "" {
		defModel = "not set"
	}
	fmt.Fprintf(stdout, "Default model: %s\n", defModel)
	managed := detectManagedClientsOnDisk(homeDir, cred)
	if len(managed) > 0 {
		fmt.Fprintf(stdout, "Configured clients: %s\n", strings.Join(managed, ", "))
	} else {
		fmt.Fprintln(stdout, "Configured clients: none")
	}
	fmt.Fprintf(stdout, "Display currency: %s\n", cur.Display)
	writeStatusLimits(stdout, cur, lims.Limits)
	return nil
}

// A missing rate leaves the amount in its own currency. Only compare
// balances in the same unit, and never turn an unknown balance into zero.
func firstStatusLimit(cur displayCurrencySetting, rows []portalLimitRow) int {
	best := -1
	var unit string
	var least *big.Rat
	tied := false
	for i, row := range rows {
		if row.Remaining == nil {
			return -1
		}
		// Compare exact decimal products in a common currency, without
		// rounding a balance to the display precision or to whole micros.
		code := row.Currency
		score := big.NewRat(*row.Remaining, 1)
		if rate := cur.usdPer(code); rate > 0 {
			factor, ok := new(big.Rat).SetString(strconv.FormatFloat(rate, 'g', -1, 64))
			if !ok {
				return -1
			}
			score.Mul(score, factor)
			code = "USD"
		}
		if i > 0 && code != unit {
			return -1
		}
		if best < 0 || score.Cmp(least) < 0 {
			best, unit, least, tied = i, code, score, false
		} else if score.Cmp(least) == 0 {
			tied = true
		}
	}
	if tied {
		return -1
	}
	return best
}

func writeStatusLimits(stdout io.Writer, cur displayCurrencySetting, rows []portalLimitRow) {
	fmt.Fprintln(stdout, "Spending limits:")
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "  No spending limit. Model access rules still apply.")
		return
	}
	amount := func(micros int64, code string) string {
		value, shown := cur.convertSingle(float64(micros)/1e6, code)
		return formatMoney(value, shown)
	}
	name := func(row portalLimitRow) string {
		return fmt.Sprintf("%s (%s)", portalPeriodLabel(row.Period), portalLayerLabel(row.Layer, row.Label))
	}
	resets := func(row portalLimitRow) string {
		if row.ResetsAt.IsZero() || row.Period == "total" {
			return ""
		}
		return "Resets " + row.ResetsAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	// What stops requests now comes first. A pause is one row for each amount.
	stopped, paused := false, map[string]bool{}
	for _, row := range rows {
		reason := ""
		switch {
		case row.paused():
			if source := portalLayerLabel(row.Layer, row.Label); !paused[source] {
				paused[source] = true
				if row.Layer == "everyone" {
					fmt.Fprintln(stdout, "  The default spending limit for everyone is zero. Ask an administrator to change the default or set a limit for you.")
					stopped = true
					continue
				}
				fmt.Fprintf(stdout, "  Spending paused (%s). New requests are refused until an administrator resumes it.\n", source)
			}
			stopped = true
			continue
		case row.Remaining == nil:
			reason = "an exchange rate is missing; ask an administrator to set it"
		case *row.Remaining == 0:
			reason = "spending limit reached"
			if at := resets(row); at != "" {
				reason += " (" + at + ")"
			}
		default:
			continue
		}
		stopped = true
		fmt.Fprintf(stdout, "  New requests are refused: %s — %s\n", name(row), reason)
	}
	if i := firstStatusLimit(cur, rows); i >= 0 && !stopped {
		first := rows[i]
		reset := resets(first)
		if reset != "" {
			reset = " (" + reset + ")"
		}
		fmt.Fprintf(stdout, "  Stops first: %s — %s left of %s%s\n", name(first), amount(*first.Remaining, first.Currency), amount(first.Limit, first.Currency), reset)
	}
	for _, row := range rows {
		if row.paused() {
			continue // named above
		}
		left := "Amount left: Pending"
		used := "Used: Pending · Limit " + amount(row.Limit, row.Currency)
		join := " · "
		if row.Remaining != nil {
			left = amount(*row.Remaining, row.Currency) + " left"
		}
		if row.Spent != nil && row.Held != nil && *row.Held >= 0 && *row.Spent <= math.MaxInt64-*row.Held {
			used = amount(*row.Spent+*row.Held, row.Currency) + " of " + amount(row.Limit, row.Currency) + " used"
			join = ", including "
		}
		line := fmt.Sprintf("  - %s: %s · %s", name(row), left, used)
		if row.Held != nil && *row.Held > 0 {
			line += join + amount(*row.Held, row.Currency) + " reserved for unfinished requests"
		}
		if at := resets(row); at != "" {
			line += " · " + at
		}
		fmt.Fprintln(stdout, line)
		if row.UnpricedRequests > 0 {
			phrase := "finished requests have an unknown cost"
			if row.UnpricedRequests == 1 {
				phrase = "finished request has an unknown cost"
			}
			if row.LowerBound == nil || *row.LowerBound {
				phrase += ", so the amount left may be too high"
			}
			fmt.Fprintf(stdout, "    %d %s.\n", row.UnpricedRequests, phrase)
		}
	}
}

func runUsageCommand(args []string, homeDir string, stdout io.Writer) error {
	fs := flag.NewFlagSet("tollarch usage", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	limitFlag := fs.Int("n", 10, "number of recent requests to display (1-100)")
	if err := fs.Parse(normalizeFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tollarch usage [-n 10]")
			return nil
		}
		return setupError{msg: strings.TrimSpace(buf.String())}
	}
	if fs.NArg() > 0 || *limitFlag < 1 || *limitFlag > 100 {
		return setupError{msg: "Usage: tollarch usage [-n 1..100]"}
	}
	cred, err := requireStoredCredentials(homeDir)
	if err != nil {
		return err
	}

	var me portalMePayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/me", &me); err != nil {
		return err
	}
	cur := normalizeCurrencySetting(me.Currency)

	var daily portalDailyPayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/usage/daily", &daily); err != nil {
		return err
	}
	var usage portalUsagePayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, fmt.Sprintf("/portal/api/usage?n=%d", *limitFlag), &usage); err != nil {
		return err
	}

	monthCost := map[string]float64{}
	monthCalls := 0
	monthUnpriced := 0
	monthPending := 0
	for _, capRow := range daily.ByCapability {
		monthCalls += capRow.Calls
		monthUnpriced += capRow.UnpricedRows
		monthPending += capRow.PendingCostRows
		for k, v := range capRow.Cost {
			monthCost[k] += v
		}
	}
	if monthCalls == 0 {
		fmt.Fprintln(stdout, "This month’s bill: No requests yet this month")
	} else {
		billText := cur.formatAmounts(monthCost, monthUnpriced, monthPending, formatMoney(0, cur.Display))
		fmt.Fprintf(stdout, "This month’s bill: %s (%d requests)\n", billText, monthCalls)
	}

	fmt.Fprintln(stdout, "Recent requests:")
	if len(usage.Recent) == 0 {
		fmt.Fprintln(stdout, "  No requests in this view")
		return nil
	}
	for _, row := range usage.Recent {
		modelLabel := row.RequestedModel
		if modelLabel == "" {
			modelLabel = strings.TrimPrefix(row.Capability, "model:")
		}
		if !row.IsSlot {
			modelLabel = strings.TrimPrefix(modelLabel, "managed/")
		}
		var costLabel string
		switch {
		case row.Charge == "not_billed":
			costLabel = "Not billed"
		case row.Charge == "unpriced":
			costLabel = "Unpriced"
		case row.Charge == "pending" || row.CostPending:
			costLabel = "Pending"
		case len(row.Cost) > 0:
			costLabel = cur.formatAmounts(row.Cost, 0, 0, formatMoney(0, cur.Display))
		default:
			costLabel = formatMoney(0, cur.Display)
		}
		if row.Charge == "unpriced_search_fee" {
			costLabel += " (Search fee not included)"
		}
		clientLabel := row.Client
		if clientLabel == "" {
			clientLabel = "-"
		}
		fmt.Fprintf(stdout, "  %s  %-10s  %-24s  %-12s  %s\n",
			row.Time.UTC().Format("2006-01-02 15:04:05Z"),
			portalUsageStatusLabel(row.Status),
			modelLabel,
			clientLabel,
			costLabel,
		)
	}
	return nil
}

func runModelsCommand(args []string, homeDir string, stdout io.Writer) error {
	fs := flag.NewFlagSet("tollarch models", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	if err := fs.Parse(normalizeFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tollarch models")
			return nil
		}
		return setupError{msg: strings.TrimSpace(buf.String())}
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Usage: tollarch models"}
	}
	cred, err := requireStoredCredentials(homeDir)
	if err != nil {
		return err
	}

	var me portalMePayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/me", &me); err != nil {
		return err
	}
	cur := normalizeCurrencySetting(me.Currency)

	var slots portalSlotsPayload
	_ = portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/slots", &slots)

	var models portalModelsPayload
	if err := portalGetJSON(cred.GatewayURL, cred.Key, "/portal/api/models", &models); err != nil {
		return err
	}

	// A gateway lists its fixed names among the models, with their status and
	// price. Older ones do not mark them there, or name them only as slots.
	var names []string
	for _, s := range slots.Slots {
		names = append(names, s.Name)
	}
	var fixed, own []portalModelDTO
	for _, m := range models.Models {
		if m.FixedName || slices.Contains(names, m.ID) {
			fixed = append(fixed, m)
		} else {
			own = append(own, m)
		}
	}
	if len(names)+len(fixed) > 0 {
		fmt.Fprintln(stdout, "Fixed model names:")
		printModels(fixed, cur, stdout)
		for _, name := range names {
			if !slices.ContainsFunc(fixed, func(m portalModelDTO) bool { return m.ID == name }) {
				fmt.Fprintf(stdout, "  %-28s  Available\n", name)
			}
		}
		fmt.Fprintln(stdout)
	}

	if len(models.Models) == 0 {
		fmt.Fprintln(stdout, "Your models: No models available yet.")
		return nil
	}
	if len(own) == 0 {
		return nil // only fixed names, listed above
	}
	readyCount := 0
	for _, m := range own {
		if m.Availability == "ready" {
			readyCount++
		}
	}
	fmt.Fprintf(stdout, "Your models (%d of %d available):\n", readyCount, len(own))
	printModels(own, cur, stdout)
	return nil
}

func printModels(models []portalModelDTO, cur displayCurrencySetting, stdout io.Writer) {
	for _, m := range models {
		status := portalAvailabilityLabel(m.Availability)
		priceText := "Unpriced"
		if m.Price != nil && (m.Price.Input != nil || m.Price.Output != nil) {
			inStr, outStr := "—", "—"
			pCur := m.Price.Currency
			if pCur == "" {
				pCur = "USD"
			}
			if m.Price.Input != nil {
				v, c := cur.convertSingle(*m.Price.Input, pCur)
				inStr = formatMoney(v, c)
			}
			if m.Price.Output != nil {
				v, c := cur.convertSingle(*m.Price.Output, pCur)
				outStr = formatMoney(v, c)
			}
			priceText = fmt.Sprintf("Input / output per 1M: %s / %s", inStr, outStr)
			if noOutput := m.ModelType == "embedding" || m.ModelType == "rerank"; noOutput && (m.Price.Output == nil || *m.Price.Output == 0) {
				priceText = "Input per 1M: " + inStr // these models return no tokens
			}
		}
		var tags []string
		if m.ClaudeCode {
			tags = append(tags, "Claude Code")
		}
		if slices.Contains(m.ClientProtocols, "openai-responses") {
			tags = append(tags, "Responses")
		} else if slices.Contains(m.ClientProtocols, "openai-chat") {
			tags = append(tags, "Chat")
		}
		tagStr := ""
		if len(tags) > 0 {
			tagStr = "  [" + strings.Join(tags, ", ") + "]"
		}
		fmt.Fprintf(stdout, "  %-28s  %-11s  %s%s\n", m.ID, status, priceText, tagStr)
	}
}
