# Cycle 3 — Messaging and Blockchain Payment

## Objective

Implement asynchronous communication and distributed transaction coordination between the platform's microservices using RabbitMQ and choreography-based Sagas, while integrating blockchain-based cryptocurrency escrow and multi-party settlement through the Payment Service.

This cycle extends the existing Restaurant and Order workflow with payment processing, failure handling, and test-network smart-contract execution.

## Scope

### In Scope

- RabbitMQ exchanges, queues, routing, and reliable message-consumption mechanisms.
- Versioned domain-event contracts for order and payment workflows.
- Choreography-based Saga coordination across participating services.
- Payment Service persistence using its independently owned PostgreSQL database.
- Payment lifecycle management, including successful, failed, and pending operations.
- Solidity smart-contract development using Foundry.
- Cryptocurrency escrow, multi-party settlement, and refund functionality.
- Deployment and interaction with the smart contract on Base Sepolia.
- Integration between the Go Payment Service and the blockchain through Ethereum JSON-RPC.
- Automated testing of event processing, Saga failure paths, payment operations, and smart-contract behaviour.
- Documentation and implementation evidence.

### Out of Scope

- Full courier assignment and delivery-management workflows.
- Native gRPC courier location streaming and Redis-based tracking.
- Customer real-time tracking through WebSockets.
- GKE deployment and production infrastructure evaluation.
- Production cryptocurrency transactions or real-fund custody.
- Cross-chain bridging and Layer-1 withdrawals.
- Firebase Cloud Messaging, iOS courier support, and the Transactional Outbox pattern.

Delivery-completion events may be simulated where necessary to validate settlement behaviour without implementing the Delivery and Tracking workflow scheduled for Cycle 4.

## Acceptance Criteria

### Messaging and Saga Coordination

- [ ] RabbitMQ is configured with the required exchanges, queues, bindings, and routing keys.
- [ ] Domain-event contracts are defined and versioned for the relevant order and payment operations.
- [ ] Participating services publish and consume events through RabbitMQ.
- [ ] Choreography-based Saga workflows handle successful and failed business operations.
- [ ] Consumers support idempotent processing, acknowledgements, retries, and dead-letter handling.
- [ ] Integration tests verify event routing, state transitions, and representative failure scenarios.

### Payment Service

- [ ] The Payment Service manages payment records and state transitions in its own PostgreSQL database.
- [ ] Payment operations integrate with the Order Service through the defined Saga events.
- [ ] Payment failures and pending settlement states are handled without corrupting order or payment records.
- [ ] Blockchain RPC failures and ambiguous transaction outcomes are handled with appropriate safeguards against duplicate effects.

### Blockchain Integration

- [ ] A Solidity smart contract implements the required escrow and multi-party settlement rules.
- [ ] The contract supports the applicable refund and failure-handling paths.
- [ ] Foundry unit, fuzz, and invariant tests validate critical contract behaviour.
- [ ] The contract is deployed and exercised on Base Sepolia using test funds.
- [ ] The Payment Service interacts with the deployed contract through Ethereum JSON-RPC.
- [ ] Representative funding, settlement, and refund scenarios are successfully demonstrated.

### Validation and Documentation

- [ ] Existing Restaurant, Order, authentication, and client workflows remain functional.
- [ ] Automated tests and CI checks pass.
- [ ] Local Docker Compose integration is validated.
- [ ] Relevant implementation evidence is captured under `docs/cycles/cycle-3/evidence/`.
- [ ] Cycle 3 documentation and the README are updated to reflect implemented functionality and remaining limitations.

## Architectural Considerations

The implementation follows the established architectural decisions:

- **ADR-001:** Microservices Architecture and Service Decomposition.
- **ADR-002:** Java and Go for Backend Microservices.
- **ADR-003:** Containerisation, Orchestration and Cloud Platform.
- **ADR-004:** Envoy Edge API Gateway and gRPC Service Communication.
- **ADR-005:** Database-per-Service and Polyglot Persistence.
- **ADR-006:** RabbitMQ and Choreography-Based Saga.
- **ADR-007:** Google Cloud Identity Platform for Authentication.
- **ADR-008:** Foundry and Base Sepolia for Blockchain Development.

Each service retains exclusive ownership of its persistent data. Distributed workflows rely on local transactions, domain events, and compensating operations where applicable.

The Transactional Outbox remains outside the prototype scope. The dual-write failure window between database commits and event publication is an accepted limitation.

Blockchain operations must distinguish transaction submission, confirmation, and settlement state. Confirmed on-chain settlements cannot be reversed through ordinary database rollback.

## Completion Criteria

Cycle 3 is complete when the defined messaging, Saga, payment, and blockchain workflows have been implemented and validated, the acceptance criteria have been satisfied, and the supporting documentation and evidence are complete.

Following successful CI validation and merge into `main`, the milestone will be formally released as **v0.3.0 — Messaging and Blockchain Payment**.
