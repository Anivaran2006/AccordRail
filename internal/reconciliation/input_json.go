package reconciliation

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

// v1 recorded integer minor units before the shared domain type was introduced.
// Preserve those bytes on replay without changing the shared decimal codec.
type recordedMoney struct{ money.Money }

func (m recordedMoney) MarshalJSON() ([]byte, error) {
	if !m.Currency().IsValid() {
		return nil, money.ErrInvalidCurrency
	}
	return json.Marshal(Money{MinorUnits: m.Amount(), Currency: m.Currency().Code()})
}

func (m *recordedMoney) UnmarshalJSON(data []byte) error {
	var v struct {
		MinorUnits *int64 `json:"minor_units"`
		Currency   string `json:"currency"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&v); err != nil {
		// Also accept the shared decimal encoding. Its strict decoder rejects
		// mixed representations and any other unknown fields.
		return json.Unmarshal(data, &m.Money)
	}
	if v.MinorUnits == nil {
		return errors.New("missing minor_units in recorded amount")
	}
	currency, err := money.ParseCurrency(v.Currency)
	if err != nil {
		return err
	}
	m.Money, err = money.New(*v.MinorUnits, currency)
	return err
}

func mapInputAmounts[A, B any](in inputFields[A], convert func(A) B) inputFields[B] {
	return inputFields[B]{
		TransactionID:      in.TransactionID,
		AgreementVersionID: in.AgreementVersionID,
		InvoiceID:          in.InvoiceID,
		RuleSetVersion:     in.RuleSetVersion,
		EvaluatedAt:        in.EvaluatedAt,
		Unit:               in.Unit,
		ContractedQuantity: in.ContractedQuantity,
		ContractUnitPrice:  convert(in.ContractUnitPrice),
		DeliveredQuantity:  in.DeliveredQuantity,
		AcceptedQuantity:   in.AcceptedQuantity,
		InvoicedQuantity:   in.InvoicedQuantity,
		InvoicedUnitPrice:  convert(in.InvoicedUnitPrice),
		InvoicedSubtotal:   convert(in.InvoicedSubtotal),
		InvoicedTax:        convert(in.InvoicedTax),
		InvoicedTotal:      convert(in.InvoicedTotal),
	}
}

func (in ReconciliationInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(mapInputAmounts(inputFields[money.Money](in), func(m money.Money) recordedMoney {
		return recordedMoney{m}
	}))
}

func (in *ReconciliationInput) UnmarshalJSON(data []byte) error {
	var fields inputFields[recordedMoney]
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fields); err != nil {
		return err
	}
	*in = ReconciliationInput(mapInputAmounts(fields, func(m recordedMoney) money.Money {
		return m.Money
	}))
	return nil
}
