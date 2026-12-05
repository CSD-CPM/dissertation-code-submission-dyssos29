
# Cycle 3 — Messaging and Blockchain Payment

## Objective

Implement asynchronous communication and distributed transaction coordination using RabbitMQ and choreography-based Sagas, alongside blockchain-based EURC escrow payments, refunds, and multi-party settlement.

This cycle extends the existing Restaurant and Order workflow with customer-authorized payments, blockchain confirmation monitoring, and failure recovery on Base Sepolia.

## Scope

### In Scope

- RabbitMQ messaging infrastructure, versioned JSON event contracts, and choreography-based Saga coordination.
- Reliable event processing, including transactional consumer idempotency, acknowledgements, retries, and dead-letter handling.
- Transactional Outbox for PostgreSQL-backed Order and Payment events: Namastack Outbox in Java and River transactional publication jobs in Go.
- Go Payment Service persistence using its independently owned PostgreSQL schema.
- Payment lifecycle management, financial holds, and recovery from failed or uncertain operations.
- One custom Solidity escrow contract developed and tested using Foundry.
- Integration with Circle's existing EURC token on Base Sepolia, subject to verification of ERC-3009 support.
- Customer-authorized, operator-sponsored funding using ERC-3009 signatures through Flutter Web and MetaMask.
- Escrow refunds and multi-party settlement with fixed restaurant, courier, and platform allocations.
- Separate operator, gas reserve, and treasury wallets, including automated test-ETH replenishment.
- Blockchain monitoring and recovery using Go-Ethereum, Alchemy RPC/WebSockets, and River.
- Risk-based blockchain confirmation using `L2_INCLUDED`, `L2_SAFE`, and `L1_FINALIZED`.
- Automated testing, simulated delivery-completion events, and implementation documentation.

### Out of Scope

- Real courier delivery workflows, dynamic assignment, and payout-recipient binding.
- Native gRPC location streaming, Redis tracking, and customer WebSocket tracking.
- Delivery-commencement enforcement and real delivery-completion verification (Cycle 4).
- GKE deployment and production infrastructure evaluation.
- Production cryptocurrency transactions, real-fund custody, and cross-chain operations.
- Automated EURC-to-ETH conversion, Firebase Cloud Messaging, iOS support, and CDC-based outbox relaying.

Cycle 3 uses one predefined courier payout wallet and a trusted delivery-completion simulator to validate settlement. Cycle 4 will implement real delivery and tracking using the same predefined courier, without dynamic dispatch.

Detailed Saga workflows, event contracts, blockchain confirmation
policies, wallet responsibilities, and recovery mechanisms are
documented in `saga-workflows.md`. Architectural decisions are
recorded in ADR-001 through ADR-009.

## Acceptance Criteria

### Messaging and Saga Coordination

- [ ] RabbitMQ exchanges, queues, bindings, and routing keys are configured.
- [ ] Versioned JSON domain-event contracts are defined for the required workflows.
- [ ] Services publish and consume events through choreography-based Sagas.
- [ ] Consumers atomically persist processed-event identifiers and business changes, and implement acknowledgements, retries, and dead-letter handling.
- [ ] The Order Service records business updates and outgoing events atomically using Spring transactions and Namastack Outbox.
- [ ] The Payment Service atomically records payment updates and River event-publication jobs using `InsertTx`.
- [ ] Asynchronous publishers retry pending events and verify RabbitMQ publisher confirms and routing before recording success.
- [ ] Funding-related events use `paymentRevision` to prevent stale state updates.
- [ ] Integration tests validate routing, state transitions, duplicate redelivery, broker outages, relay restarts, and transactional rollback.

### Payment Service

- [ ] Payment records and state transitions are persisted in the Payment Service's PostgreSQL schema.
- [ ] Payment operations integrate with the Order Service through Saga events.
- [ ] Restaurant actions require verified escrow funding and no active financial hold.
- [ ] Payment states support funding, refund, and settlement lifecycles.
- [ ] Failed or uncertain operations are reconciled before potentially duplicating blockchain transactions.
- [ ] Financial holds and blockchain reorganizations are handled without corrupting business states.

### Blockchain Integration

- [ ] The deployed EURC token's required ERC-3009 capabilities are verified.
- [ ] One custom Solidity contract manages independent escrows with immutable payout terms.
- [ ] Customers authorize funding through wallet signatures without paying transaction gas.
- [ ] The contract implements refunds and multi-party settlement with duplicate-operation protection.
- [ ] Foundry unit, fuzz, and invariant tests validate critical contract behaviour.
- [ ] The contract is deployed and exercised on Base Sepolia.
- [ ] Operator gas funding and separate wallet responsibilities are validated.
- [ ] Representative funding, refund, and settlement workflows are demonstrated.

### Blockchain Monitoring and Recovery

- [ ] Go-Ethereum and Alchemy RPC/WebSockets provide blockchain monitoring and verification.
- [ ] `L2_INCLUDED` funding enables restaurant actions.
- [ ] `L2_SAFE` funding produces `payment.escrow-safe` for Cycle 4 integration.
- [ ] Refunds and settlements are reported as completed only after `L1_FINALIZED`.
- [ ] Blockchain reorganizations and uncertain transaction outcomes are detected and reconciled.
- [ ] River supports durable blockchain verification/recovery jobs and separately defined RabbitMQ publication jobs.

### Validation and Documentation

- [ ] Existing Restaurant, Order, authentication, and client functionality remains operational.
- [ ] End-to-end tests validate successful payment, rejection/refund, and simulated delivery settlement.
- [ ] Outbox and consumer-recovery tests show that committed events survive publisher failures and duplicate deliveries do not repeat business effects.
- [ ] Automated tests, CI checks, and local Docker Compose integration pass.
- [ ] Implementation evidence is saved under `docs/cycles/cycle-3/evidence/`.
- [ ] Documentation and README reflect implemented functionality and known limitations.

## Completion Criteria

Cycle 3 is complete when the messaging, Saga, payment, and blockchain workflows are implemented and validated, all acceptance criteria are satisfied, and supporting documentation and evidence are complete.

Following successful CI validation and merge into `main`, the milestone will be released as **v0.3.0 — Messaging and Blockchain Payment**.
