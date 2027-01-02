package agreement

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

var (
	// ErrInvalidTerms indicates incomplete or inconsistent commercial terms.
	ErrInvalidTerms = errors.New("invalid agreement terms")
)

// LineItem describes one priced product or service in the agreement.
// Unit prices must be non-negative; negative adjustments or credits are
// modeled separately rather than as negative line-item prices.
type LineItem struct {
	lineID           string
	description      string
	quantity         int64
	unit             string
	unitPrice        money.Money
	deliveryDeadline time.Time
}

// NewLineItem validates and creates a commercial line item.
func NewLineItem(lineID, description string, quantity int64, unit string, unitPrice money.Money, deliveryDeadline time.Time) (LineItem, error) {
	lineID = strings.TrimSpace(lineID)
	description = strings.TrimSpace(description)
	unit = strings.TrimSpace(unit)
	if !unitPrice.Currency().IsValid() {
		return LineItem{}, money.ErrInvalidCurrency
	}
	if unitPrice.IsNegative() {
		return LineItem{}, fmt.Errorf("%w: unit price cannot be negative", ErrInvalidTerms)
	}
	if lineID == "" || description == "" || unit == "" || quantity <= 0 {
		return LineItem{}, ErrInvalidTerms
	}
	if !deliveryDeadline.IsZero() {
		deliveryDeadline = deliveryDeadline.UTC()
	}
	return LineItem{
		lineID:           lineID,
		description:      description,
		quantity:         quantity,
		unit:             unit,
		unitPrice:        unitPrice,
		deliveryDeadline: deliveryDeadline,
	}, nil
}

// LineID returns the line item's stable trimmed identifier.
func (i LineItem) LineID() string {
	return i.lineID
}

// Description returns the line item's trimmed description.
func (i LineItem) Description() string {
	return i.description
}

// Quantity returns the exact integer quantity.
func (i LineItem) Quantity() int64 {
	return i.quantity
}

// Unit returns the line item's trimmed unit of measure (for example, "unit", "kg", "pallet").
func (i LineItem) Unit() string {
	return i.unit
}

// UnitPrice returns the line item's immutable exact price.
func (i LineItem) UnitPrice() money.Money {
	return i.unitPrice
}

// DeliveryDeadline returns the deadline normalized to UTC, or the zero time when unset.
func (i LineItem) DeliveryDeadline() time.Time {
	return i.deliveryDeadline
}

func (i LineItem) valid(currency money.Currency) bool {
	return strings.TrimSpace(i.lineID) != "" &&
		strings.TrimSpace(i.description) != "" &&
		strings.TrimSpace(i.unit) != "" &&
		i.quantity > 0 &&
		i.unitPrice.Currency().IsValid() &&
		!i.unitPrice.IsNegative() &&
		i.unitPrice.Currency() == currency &&
		(i.deliveryDeadline.IsZero() || i.deliveryDeadline.Location() == time.UTC)
}

// Terms is an immutable structured snapshot of an agreement's commercial terms.
type Terms struct {
	currency           money.Currency
	lineItems          []LineItem
	acceptanceCriteria string
	paymentTermDays    int64
}

// NewTerms validates and creates a defensively copied terms value.
func NewTerms(currencyCode string, lineItems []LineItem, acceptanceCriteria string, paymentTermDays int64) (Terms, error) {
	currency, err := money.ParseCurrency(strings.TrimSpace(currencyCode))
	if err != nil {
		return Terms{}, err
	}
	acceptanceCriteria = strings.TrimSpace(acceptanceCriteria)
	if len(lineItems) == 0 || acceptanceCriteria == "" || paymentTermDays < 0 {
		return Terms{}, ErrInvalidTerms
	}
	copiedItems := append([]LineItem(nil), lineItems...)
	seenIDs := make(map[string]struct{}, len(copiedItems))
	for _, item := range copiedItems {
		if !item.valid(currency) {
			return Terms{}, ErrInvalidTerms
		}
		id := strings.TrimSpace(item.lineID)
		if _, dup := seenIDs[id]; dup {
			return Terms{}, fmt.Errorf("%w: %q", ErrDuplicateLineItemID, id)
		}
		seenIDs[id] = struct{}{}
	}
	return Terms{
		currency:           currency,
		lineItems:          copiedItems,
		acceptanceCriteria: acceptanceCriteria,
		paymentTermDays:    paymentTermDays,
	}, nil
}

// Currency returns the terms' validated ISO 4217 currency.
func (t Terms) Currency() money.Currency {
	return t.currency
}

// CurrencyCode returns the terms' explicit ISO 4217 currency code.
func (t Terms) CurrencyCode() string {
	return t.currency.Code()
}

// LineItems returns a defensive copy of the line items.
func (t Terms) LineItems() []LineItem {
	return append([]LineItem(nil), t.lineItems...)
}

// LineItemByID returns a copy of the line item with the given trimmed identifier.
func (t Terms) LineItemByID(id string) (LineItem, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return LineItem{}, false
	}
	for _, item := range t.lineItems {
		if strings.TrimSpace(item.lineID) == id {
			return item, true
		}
	}
	return LineItem{}, false
}

// AcceptanceCriteria returns the terms' acceptance criteria.
func (t Terms) AcceptanceCriteria() string {
	return t.acceptanceCriteria
}

// PaymentTermDays returns the non-negative payment term in days.
func (t Terms) PaymentTermDays() int64 {
	return t.paymentTermDays
}

func (t Terms) valid() bool {
	if !t.currency.IsValid() || len(t.lineItems) == 0 ||
		strings.TrimSpace(t.acceptanceCriteria) == "" || t.paymentTermDays < 0 {
		return false
	}
	seenIDs := make(map[string]struct{}, len(t.lineItems))
	for _, item := range t.lineItems {
		if !item.valid(t.currency) {
			return false
		}
		id := strings.TrimSpace(item.lineID)
		if _, dup := seenIDs[id]; dup {
			return false
		}
		seenIDs[id] = struct{}{}
	}
	return true
}

func (t Terms) clone() Terms {
	t.lineItems = append([]LineItem(nil), t.lineItems...)
	return t
}
