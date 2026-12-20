-- +goose Up

-- Imported business facts are separate from the financial lifecycle.
CREATE TABLE public.payment_saga_state (
    payment_id UUID PRIMARY KEY
        REFERENCES public.payments(id) ON DELETE CASCADE,
    restaurant_decision VARCHAR(16) NOT NULL DEFAULT 'UNDECIDED'
        CHECK (restaurant_decision IN ('UNDECIDED', 'ACCEPTED', 'REJECTED')),
    decision_event_id UUID UNIQUE,
    decision_occurred_at TIMESTAMPTZ,
    delivery_id UUID UNIQUE,
    delivery_event_id UUID UNIQUE,
    delivery_completed_at TIMESTAMPTZ,
    delivery_producer TEXT
        CHECK (delivery_producer IN ('delivery-test-simulator', 'delivery-tracking-service')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),

    CONSTRAINT chk_saga_decision_evidence CHECK (
        (restaurant_decision = 'UNDECIDED'
            AND decision_event_id IS NULL AND decision_occurred_at IS NULL)
        OR (restaurant_decision IN ('ACCEPTED', 'REJECTED')
            AND decision_event_id IS NOT NULL AND decision_occurred_at IS NOT NULL)
    ),
    CONSTRAINT chk_saga_delivery_evidence CHECK (
        (delivery_id IS NULL AND delivery_event_id IS NULL
            AND delivery_completed_at IS NULL AND delivery_producer IS NULL)
        OR (delivery_id IS NOT NULL AND delivery_event_id IS NOT NULL
            AND delivery_completed_at IS NOT NULL AND delivery_producer IS NOT NULL)
    ),
    CHECK (updated_at >= created_at)
);

ALTER TABLE public.payment_saga_state OWNER TO payment_service_user;

-- An event may conflict with previous business facts without replacing them.
CREATE TABLE public.payment_saga_conflicts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id UUID NOT NULL
        REFERENCES public.payment_saga_state(payment_id) ON DELETE RESTRICT,
    event_id UUID NOT NULL,
    event_type TEXT NOT NULL
        CHECK (event_type IN ('order.accepted', 'order.rejected', 'delivery.completed')),
    reason_code TEXT NOT NULL CHECK (reason_code IN (
        'CONFLICTING_RESTAURANT_DECISION',
        'CONFLICTING_DELIVERY',
        'REJECTED_ORDER_DELIVERY'
    )),
    reason_detail TEXT NOT NULL CHECK (length(trim(reason_detail)) > 0),
    evidence JSONB NOT NULL CHECK (jsonb_typeof(evidence) = 'object'
        AND evidence <> '{}'::jsonb),
    detected_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    resolved_at TIMESTAMPTZ,
    UNIQUE (payment_id, event_id),
    CHECK (resolved_at IS NULL OR resolved_at >= detected_at)
);

ALTER TABLE public.payment_saga_conflicts OWNER TO payment_service_user;

CREATE INDEX idx_payment_saga_unresolved_conflicts
    ON public.payment_saga_conflicts(payment_id)
    WHERE resolved_at IS NULL;

-- No historical restaurant or delivery facts are invented during migration.
LOCK TABLE public.payments IN SHARE ROW EXCLUSIVE MODE;

INSERT INTO public.payment_saga_state (payment_id)
SELECT id FROM public.payments;

-- Every new Payment starts with an empty Saga state in the same transaction,
-- regardless of which trusted persistence path creates it.
-- +goose StatementBegin
CREATE FUNCTION public.initialize_payment_saga_state()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    INSERT INTO public.payment_saga_state (payment_id)
    VALUES (NEW.id);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION public.initialize_payment_saga_state() OWNER TO payment_service_user;

CREATE TRIGGER trg_initialize_payment_saga_state
AFTER INSERT ON public.payments
FOR EACH ROW EXECUTE FUNCTION public.initialize_payment_saga_state();
