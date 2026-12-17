package windowkeeper

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Catalog interface {
	List(context.Context) ([]AccountRef, error)
}

type Prober interface {
	Probe(context.Context, AccountRef) (Snapshot, error)
}

type Sender interface {
	Send(context.Context, AccountRef, Settings) (SendResult, error)
}

type Keeper struct {
	Store   Store
	Catalog Catalog
	Prober  Prober
	Sender  Sender
	Owner   string
	Now     func() time.Time
	Wake    chan struct{}
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now().UTC()
}

func (k *Keeper) Recover(ctx context.Context) error {
	if err := k.Store.ReleaseAll(ctx); err != nil {
		return err
	}
	return k.Store.RequeueStarted(ctx, k.now())
}

func (k *Keeper) Run(ctx context.Context) {
	_ = k.Recover(ctx)
	for {
		if ctx.Err() != nil {
			return
		}
		_ = k.Process(ctx, k.now())
		timer := time.NewTimer(k.sleepFor(ctx))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-k.Wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (k *Keeper) WakeUp() {
	if k.Wake == nil {
		return
	}
	select {
	case k.Wake <- struct{}{}:
	default:
	}
}

func (k *Keeper) sleepFor(ctx context.Context) time.Duration {
	settings, _, _ := k.Store.LoadSettings(ctx)
	poll := time.Duration(settings.PollSeconds) * time.Second
	if poll <= 0 {
		poll = 20 * time.Second
	}
	accounts, err := k.Store.ListAccounts(ctx)
	if err != nil {
		return poll
	}
	now := k.now()
	wait := poll
	for _, account := range accounts {
		if account.Disabled || account.Unavailable || account.PauseReason != "" {
			continue
		}
		override := decodeOverride(account.OverrideJSON)
		if !((settings.Enabled && override.Enabled != "off") || override.Enabled == "on") {
			continue
		}
		if account.NotBefore.IsZero() {
			return time.Second
		}
		if delta := account.NotBefore.Sub(now); delta > 0 && delta < wait {
			wait = delta
		}
	}
	if wait < time.Second {
		return time.Second
	}
	return wait
}

func (k *Keeper) Process(ctx context.Context, now time.Time) error {
	settings, ok, err := k.Store.LoadSettings(ctx)
	if err != nil {
		return err
	}
	if !ok {
		settings = DefaultSettings()
	}
	if k.Catalog == nil {
		return nil
	}
	accounts, err := k.Store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		hasForceOn := false
		for _, acc := range accounts {
			if decodeOverride(acc.OverrideJSON).Enabled == "on" {
				hasForceOn = true
				break
			}
		}
		if !hasForceOn {
			return nil
		}
	}
	refs, err := k.Catalog.List(ctx)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if err := k.Store.TouchAccount(ctx, Account{
			AuthID: ref.AuthID, AuthIndex: ref.AuthIndex, AccountID: ref.AccountID,
			Email: ref.Email, Name: ref.Name, PlanType: ref.Plan, Disabled: ref.Disabled, Unavailable: ref.Unavailable,
		}); err != nil {
			return err
		}
	}
	accounts, err = k.Store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	known := map[string]AccountRef{}
	for _, ref := range refs {
		known[ref.AuthID] = ref
	}
	poll := time.Duration(settings.PollSeconds) * time.Second
	var runnable []AccountRef
	for _, account := range accounts {
		ref, ok := known[account.AuthID]
		if !ok {
			if !account.Unavailable || account.NotBefore.IsZero() {
				account.Unavailable = true
				_ = k.Store.TouchAccount(ctx, account)
				_ = k.Store.SetNotBefore(ctx, account.AuthID, now.Add(poll))
			}
			continue
		}
		if ref.Disabled || ref.Unavailable {
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, now.Add(poll))
			continue
		}
		if ref.NextRetryAfter.After(now) {
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, ref.NextRetryAfter)
			continue
		}
		override := decodeOverride(account.OverrideJSON)
		if !((settings.Enabled && override.Enabled != "off") || override.Enabled == "on") {
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, now.Add(poll))
			continue
		}
		if account.PauseReason == "reauth" {
			// Auto self-healing check every 15m
			if !account.NotBefore.After(now) {
				if probeErr := k.observe(ctx, ref, settings, now); probeErr == nil {
					_ = k.Store.SetPause(ctx, ref.AuthID, "")
					account.PauseReason = ""
				} else {
					_ = k.Store.SetNotBefore(ctx, ref.AuthID, now.Add(15*time.Minute))
					continue
				}
			} else {
				continue
			}
		} else if account.PauseReason != "" {
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, now.Add(poll))
			continue
		}
		if account.NotBefore.After(now) {
			continue
		}
		runnable = append(runnable, ref)
	}

	if len(runnable) == 0 {
		return nil
	}

	maxWorkers := settings.MaxConcurrentSends
	if maxWorkers <= 0 {
		maxWorkers = 4
	}
	if maxWorkers > len(runnable) {
		maxWorkers = len(runnable)
	}

	sem := make(chan struct{}, maxWorkers)
	var wg sync.WaitGroup
	for _, r := range runnable {
		targetRef := r
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_ = k.processOne(ctx, targetRef, settings, now, false)
		}()
	}
	wg.Wait()
	return nil
}

func (k *Keeper) Activate(ctx context.Context, authID string) error {
	settings, _, err := k.settings(ctx)
	if err != nil {
		return err
	}
	ref, err := k.ref(ctx, authID)
	if err != nil {
		return err
	}
	return k.processOne(ctx, ref, settings, k.now(), true)
}

func (k *Keeper) Probe(ctx context.Context, authID string) error {
	settings, _, err := k.settings(ctx)
	if err != nil {
		return err
	}
	ref, err := k.ref(ctx, authID)
	if err != nil {
		return err
	}
	return k.observe(ctx, ref, settings, k.now())
}

func (k *Keeper) processOne(ctx context.Context, ref AccountRef, settings Settings, now time.Time, forceManual bool) error {
	override := decodeOverride(loadOverride(ctx, k, ref.AuthID))
	autoAllowed := (settings.Enabled && override.Enabled != "off") || override.Enabled == "on"
	if (!forceManual && !autoAllowed) || ref.Disabled || ref.Unavailable || (!forceManual && ref.NextRetryAfter.After(now)) {
		if forceManual {
			switch {
			case ref.Disabled:
				return errors.New("account is disabled")
			case ref.Unavailable:
				return errors.New("account is unavailable")
			}
		}
		return nil
	}
	effective := settings
	if override.Model != "" {
		effective.Model = override.Model
	}
	until := now.Add(time.Duration(settings.RequestTimeoutSeconds+30) * time.Second)
	claimed, err := k.Store.Claim(ctx, ref.AuthID, k.Owner, now, until)
	if err != nil {
		return err
	}
	if !claimed {
		if forceManual {
			return errors.New("account is busy; retry shortly")
		}
		return nil
	}
	defer k.Store.Release(context.WithoutCancel(ctx), ref.AuthID, k.Owner)
	accounts, _ := k.Store.ListAccounts(ctx)
	for _, account := range accounts {
		if account.AuthID == ref.AuthID && account.PauseReason != "" {
			if forceManual {
				return errors.New("account is paused: " + account.PauseReason)
			}
			return nil
		}
	}
	probeCtx := ctx
	var probeCancel context.CancelFunc
	if settings.RequestTimeoutSeconds > 0 {
		probeCtx, probeCancel = context.WithTimeout(ctx, time.Duration(settings.RequestTimeoutSeconds)*time.Second)
	}
	result, err := k.observeAndAdvance(probeCtx, ref, effective, now)
	if probeCancel != nil {
		probeCancel()
	}
	if err != nil {
		next := now.Add(time.Duration(settings.PollSeconds) * time.Second)
		var statusErr interface{ StatusCode() int }
		if errors.As(err, &statusErr) && statusErr.StatusCode() >= 500 {
			next = now.Add(time.Duration(settings.RetryBaseSeconds) * time.Second)
		}
		_ = k.Store.SetNotBefore(ctx, ref.AuthID, next)
		if forceManual {
			return err
		}
		return nil
	}
	if forceManual && len(result.States) > 0 {
		hasDue := false
		for i := range result.States {
			if result.States[i].Gating && result.States[i].Phase != PhaseBlocked {
				result.States[i].Phase = PhaseDue
				result.States[i].SeenBlocked = true
				result.States[i].Hypothesis = ""
				hasDue = true
			}
		}
		if hasDue {
			_ = k.Store.SaveWindows(ctx, ref.AuthID, result.States)
		}
	}
	poll := time.Duration(settings.PollSeconds) * time.Second
	next := now.Add(poll)
	if (result.Action == ActionWait || result.Action == ActionBaseline || result.Action == ActionIdle) && !result.NotBefore.IsZero() && result.NotBefore.After(now) {
		next = result.NotBefore
	}
	attemptNo := 1
	if forceManual {
		// Manual activate always sends and records an attempt, even when the
		// automatic clock would wait / skip (HasSuccess, MaxAttempts, Action!=Send).
		result.Generation = "manual:" + strconv.FormatInt(now.UnixMilli(), 10)
	} else {
		if result.Action != ActionSend {
			return k.Store.SetNotBefore(ctx, ref.AuthID, next)
		}
		done, err := k.Store.HasSuccess(ctx, ref.AuthID, result.Generation)
		if err != nil || done {
			return k.Store.SetNotBefore(ctx, ref.AuthID, next)
		}
		priorAttempts, err := k.Store.AttemptCount(ctx, ref.AuthID, result.Generation)
		if err != nil {
			return err
		}
		attemptNo = priorAttempts + 1
		if attemptNo > settings.MaxAttempts {
			stopGeneration(result.States)
			if err := k.Store.SaveWindows(ctx, ref.AuthID, result.States); err != nil {
				return err
			}
			return k.Store.SetNotBefore(ctx, ref.AuthID, next)
		}
	}
	id, err := k.Store.StartAttempt(ctx, Attempt{
		AccountID: ref.AuthID, GenerationKey: result.Generation, StartedAt: now, AttemptNo: attemptNo,
	})
	if err != nil {
		return err
	}
	attemptFinished := false
	defer func() {
		if !attemptFinished {
			_ = k.Store.FinishAttempt(context.WithoutCancel(ctx), id, AttemptFinish{
				Status:  "interrupted",
				Kind:    ErrKindRetry,
				Excerpt: "activation interrupted before completion",
			})
		}
	}()
	sendCtx := ctx
	var sendCancel context.CancelFunc
	if settings.RequestTimeoutSeconds > 0 {
		sendCtx, sendCancel = context.WithTimeout(ctx, time.Duration(settings.RequestTimeoutSeconds)*time.Second)
	}
	sent, err := k.Sender.Send(sendCtx, ref, effective)
	if sendCancel != nil {
		sendCancel()
	}
	afterNow := k.now()
	if err != nil || !sent.OK {
		excerpt := sent.Excerpt
		if err != nil && strings.TrimSpace(excerpt) == "" {
			excerpt = err.Error()
		}
		kind := sent.Kind
		if err != nil {
			if sent.Status != 0 {
				kind = Classify(sent.Status, "")
			} else {
				kind = ErrKindRetry
			}
		}
		if kind == "" {
			kind = Classify(sent.Status, "")
		}
		decision := Decide(sent.Status, kind, attemptNo, settings.MaxAttempts)
		_ = k.Store.FinishAttempt(context.WithoutCancel(ctx), id, FinishFromSend("failed", sent, kind, trim(excerpt)))
		attemptFinished = true
		if decision.Action == PolicyActionPause {
			reason := "reauth"
			if kind == ErrKindConfig {
				reason = "config"
			}
			_ = k.Store.SetPause(ctx, ref.AuthID, reason)
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, afterNow.Add(poll))
		} else if decision.Action == PolicyActionProbe {
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, afterNow.Add(poll))
		} else if decision.Action == PolicyActionStop {
			stopGeneration(result.States)
			if saveErr := k.Store.SaveWindows(ctx, ref.AuthID, result.States); saveErr != nil {
				return saveErr
			}
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, next)
		} else {
			jitter := float64(afterNow.UnixNano()%1000) / 1000
			_ = k.Store.SetNotBefore(ctx, ref.AuthID, afterNow.Add(Delay(attemptNo, time.Duration(settings.RetryBaseSeconds)*time.Second, time.Duration(settings.RetryMaxSeconds)*time.Second, jitter)))
		}
		if forceManual {
			if err != nil {
				return err
			}
			if strings.TrimSpace(excerpt) != "" {
				return errors.New(trim(excerpt))
			}
			if sent.Status > 0 {
				return errors.New("activation failed with HTTP " + strconv.Itoa(sent.Status))
			}
			return errors.New("activation send failed")
		}
		return nil
	}
	before := map[string]State{}
	for _, state := range result.States {
		before[Key(state)] = state
	}
	if k.Now == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	judgeNow := k.now()
	postProbeCtx := ctx
	var postProbeCancel context.CancelFunc
	if settings.RequestTimeoutSeconds > 0 {
		postProbeCtx, postProbeCancel = context.WithTimeout(ctx, time.Duration(settings.RequestTimeoutSeconds)*time.Second)
	}
	observeErr := k.observe(postProbeCtx, ref, effective, judgeNow)
	if postProbeCancel != nil {
		postProbeCancel()
	}
	after, loadErr := k.Store.LoadWindows(ctx, ref.AuthID)
	if loadErr != nil {
		return loadErr
	}
	for i := range after {
		prev, ok := before[Key(after[i])]
		if !ok || prev.Phase != PhaseDue {
			continue
		}
		if observeErr != nil {
			after[i].Hypothesis = PhaseInconclusive
			after[i].Phase = PhaseInconclusive
			continue
		}
		after[i].Hypothesis = Judge(prev.StartsAt, prev.EndsAt, after[i].StartsAt, after[i].EndsAt, judgeNow, time.Duration(after[i].PeriodSeconds)*time.Second, time.Duration(settings.SkewSeconds)*time.Second)
		switch after[i].Hypothesis {
		case PhaseAnchored:
			after[i].Phase = PhaseAnchored
		case PhaseFixed:
			after[i].Phase = PhaseFixed
		default:
			after[i].Phase = PhaseInconclusive
		}
	}
	if err := k.Store.SaveWindows(ctx, ref.AuthID, after); err != nil {
		return err
	}
	if err := k.Store.FinishAttempt(context.WithoutCancel(ctx), id, FinishFromSend("succeeded", sent, "", trim(sent.Excerpt))); err != nil {
		return err
	}
	attemptFinished = true
	return k.Store.SetNotBefore(ctx, ref.AuthID, judgeNow.Add(poll))
}

func stopGeneration(states []State) {
	for i := range states {
		if states[i].Phase == PhaseDue {
			states[i].Phase = PhaseStopped
			states[i].Hypothesis = "retry_exhausted"
		}
	}
}

func (k *Keeper) observe(ctx context.Context, ref AccountRef, settings Settings, now time.Time) error {
	_, err := k.observeAndAdvance(ctx, ref, settings, now)
	return err
}

func (k *Keeper) observeAndAdvance(ctx context.Context, ref AccountRef, settings Settings, now time.Time) (Result, error) {
	snap, err := k.Prober.Probe(ctx, ref)
	if err != nil {
		return Result{}, err
	}
	windows := MarkOtherModels(snap.Windows, settings.Model)
	windows = Select(windows, Options{
		Kinds: settings.Kinds, IncludeCodeReview: settings.IncludeCodeReview,
		IncludeAdditional: settings.IncludeAdditional, Model: settings.Model,
	})
	prev, err := k.Store.LoadWindows(ctx, ref.AuthID)
	if err != nil {
		return Result{}, err
	}
	advanced := AdvanceWithMode(prev, windows, now, time.Duration(settings.SkewSeconds)*time.Second, settings.WindowMode)
	plan := snap.PlanType
	if plan == "" {
		plan = ref.Plan
	}
	group := Group(plan)
	if err := k.Store.SetPlan(ctx, ref.AuthID, plan, group, Mismatch(group, windows)); err != nil {
		return Result{}, err
	}
	if err := k.Store.SaveWindows(ctx, ref.AuthID, advanced.States); err != nil {
		return Result{}, err
	}
	return advanced, nil
}

func (k *Keeper) settings(ctx context.Context) (Settings, bool, error) {
	settings, ok, err := k.Store.LoadSettings(ctx)
	if err != nil {
		return Settings{}, false, err
	}
	if !ok {
		settings = DefaultSettings()
	}
	return settings, ok, nil
}

func (k *Keeper) ref(ctx context.Context, authID string) (AccountRef, error) {
	refs, err := k.Catalog.List(ctx)
	if err != nil {
		return AccountRef{}, err
	}
	for _, ref := range refs {
		if ref.AuthID == authID {
			return ref, nil
		}
	}
	return AccountRef{}, errNotFound
}

var errNotFound = errString("account not found")

type errString string

func (e errString) Error() string { return string(e) }

type accountOverride struct {
	Enabled string `json:"enabled"`
	Model   string `json:"model"`
}

func decodeOverride(raw string) accountOverride {
	var override accountOverride
	_ = json.Unmarshal([]byte(raw), &override)
	return override
}

func loadOverride(ctx context.Context, k *Keeper, authID string) string {
	accounts, err := k.Store.ListAccounts(ctx)
	if err != nil {
		return ""
	}
	for _, account := range accounts {
		if account.AuthID == authID {
			return account.OverrideJSON
		}
	}
	return ""
}

func trim(text string) string {
	return clipExcerpt(text)
}
