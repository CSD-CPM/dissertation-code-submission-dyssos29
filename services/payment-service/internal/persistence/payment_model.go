package persistence

import (
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

// paymentRecord is the database representation of
// public.payments.
//
// Keep database mapping separate from the domain
// Payment type. Goose remains authoritative for schema.
type paymentRecord struct {
	bun.BaseModel `bun:"table:payments,alias:p"`

	ID              string    `bun:"id,pk,type:uuid"`
	OrderID         string    `bun:"order_id,type:uuid"`
	CustomerID      string    `bun:"customer_id"`
	RestaurantID    string    `bun:"restaurant_id,type:uuid"`
	Currency        string    `bun:"currency"`
	TotalMinorUnits int64     `bun:"total_minor_units"`
	Status          string    `bun:"status"`
	Revision        int64     `bun:"payment_revision"`
	CreatedAt       time.Time `bun:"created_at"`
	UpdatedAt       time.Time `bun:"updated_at"`
}

// toDomain validates the database snapshot before
// returning it to business/application code.
func (r paymentRecord) toDomain() (domain.Payment, error) {
	payment := domain.Payment{
		ID:              r.ID,
		OrderID:         r.OrderID,
		CustomerID:      r.CustomerID,
		RestaurantID:    r.RestaurantID,
		Currency:        r.Currency,
		TotalMinorUnits: r.TotalMinorUnits,
		Status:          domain.PaymentStatus(r.Status),
		Revision:        r.Revision,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
	}

	if err := payment.Validate(); err != nil {
		return domain.Payment{}, err
	}

	return payment, nil
}
