package worker

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

func (h Hedge) recoverTreasury(ctx context.Context, p Purchase, at time.Time) error {
	if p.Venue != h.VenueTag || p.Account != h.Account {
		return errors.New("treasury venue or account differs from the persisted purchase")
	}
	if p.Venue != venue.SimulatedVenueTag {
		if now := h.Now(); now.After(at) {
			at = now
		}
	}
	if at.Before(p.Fill.Expiry) {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, h.CallTimeout)
	actual, err := h.Venue.LookupPurchase(call, p.ID)
	cancel()
	if err != nil {
		return fmt.Errorf("reconcile treasury execution: %w", err)
	}
	if _, err := actual.PurchaseIdentity(p.ID); err != nil {
		return fmt.Errorf("verify treasury settlement identity: %w", err)
	}
	if actual.ExecutionID != p.Fill.ExecutionID ||
		actual.Venue != p.Fill.Venue || actual.Ref != p.Fill.Ref {
		return errors.New("treasury settlement evidence is for a different execution")
	}
	if validUint(actual.SettlementCredit) {
		return h.closeTreasury(ctx, p, actual, actual.SettlementCredit, nil)
	}
	if actual.OptionType != venue.OptionTypePut && actual.OptionType != venue.OptionTypeCall {
		return nil
	}
	if actual.Underlying == "" || !validUint(actual.Strike) || actual.Strike.Sign() == 0 ||
		!validUint(actual.Quantity) || actual.Quantity.Sign() == 0 || actual.Expiry.IsZero() ||
		at.Before(actual.Expiry) {
		return nil
	}
	settlement, err := scanSettlement(ctx, h.Venue, actual.Ref)
	if err != nil {
		return fmt.Errorf("settle treasury execution: %w", err)
	}
	if !validSettlementPrice(settlement) || settlement.SettledAt.Before(actual.Expiry) || settlement.SettledAt.After(at) {
		return errors.New("invalid treasury settlement evidence")
	}
	credit := new(big.Int)
	switch {
	case actual.OptionType == venue.OptionTypePut:
		credit = putPayoff(actual.Quantity, actual.Strike, settlement.Price, h.PriceScale)
	case settlement.Price.Cmp(actual.Strike) > 0:
		credit = positivePayoff(actual.Quantity, settlement.Price, actual.Strike, h.PriceScale)
	}
	return h.closeTreasury(ctx, p, actual, credit, &settlement)
}

func (h Hedge) closeTreasury(ctx context.Context, p Purchase, evidence venue.Fill,
	credit *big.Int, settlement *venue.Settlement,
) error {
	ref := p.ID.Key()
	changed := false
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		var current Purchase
		found, err := tx.Get(h.bucket(), ref, &current)
		if err != nil {
			return fmt.Errorf("read treasury entry before booking credit: %w", err)
		}
		if !found || current.Status != purchaseTreasury {
			return nil
		}
		current.Status, current.Credit, current.Settlement = purchaseClosed, credit, settlement
		current.Evidence = &evidence
		changed = true
		return tx.Put(h.bucket(), ref, current)
	})
	if err != nil {
		return fmt.Errorf("book treasury settlement: %w", err)
	}
	if changed {
		h.Logger.InfoContext(ctx, "treasury execution settled", "venue", p.Fill.Venue, "purchase", ref, "credit", credit.String())
	}
	return nil
}
