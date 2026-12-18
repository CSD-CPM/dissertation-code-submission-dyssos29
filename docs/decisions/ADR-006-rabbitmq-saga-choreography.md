# ADR-006 — RabbitMQ and Choreography-Based Saga

## Context

Order processing, payment, delivery, and settlement span multiple independently owned microservices and datastores.

A distributed database transaction would tightly couple these services and is unsuitable for the platform. A mechanism is therefore needed to coordinate operations and handle failures without relying on a shared transaction.

## Decision

Use a **choreography-based Saga** with **RabbitMQ** and AMQP 0-9-1 for asynchronous domain-event communication.

Each participating service reacts to relevant events, performs its local operation, and publishes the resulting event for other interested services.

No dedicated Saga orchestrator is introduced.

For the PostgreSQL-backed **Order Service (Java/Spring Boot)** and **Payment Service (Go)**, adopt the **Transactional Outbox pattern** to persist business-state changes and their outgoing domain events atomically in each service's own PostgreSQL transaction:

- **Order Service:** use **Namastack Outbox** with Spring's transaction management and its RabbitMQ publishing integration.
- **Payment Service:** use **River transactional enqueueing** (`InsertTx`) to persist immutable RabbitMQ-publication jobs in the same transaction as the associated payment-state change. River workers then publish the events through the Go RabbitMQ client.

Both approaches use database-backed, asynchronous publication with **at-least-once delivery**, and both require persistent, transactionally idempotent consumers. They do not change the nine versioned Saga event contracts.

## Rationale

### Choreography instead of orchestration

Choreography is more suitable for this prototype because the distributed workflows involve a relatively small number of services with clear responsibilities.

Each service can react to domain events such as payment success, payment failure, restaurant acceptance, or delivery completion while retaining ownership of its own state and business logic.

An orchestrated Saga would require a central coordinator responsible for controlling the workflow. Although this coordinator need not be a separate deployable service, it would introduce additional coordination logic, workflow state management, and a central dependency. Orchestration provides clearer workflow visibility for large or highly complex workflows, but adds responsibilities that are unnecessary for this prototype.

Choreography therefore better matches the project's goals of:

- loose coupling between microservices;
- event-driven communication;
- independent service ownership;
- avoiding an additional orchestration component;
- keeping the prototype architecture relatively simple.

The trade-off is that workflow dependencies become harder to observe as the number of participants grows, so orchestration could become preferable if the workflow becomes substantially more complex.

### RabbitMQ instead of alternative brokers

RabbitMQ was selected because its queue-oriented messaging model closely matches the requirements of Saga-based business workflows.

It provides:

- exchanges and flexible event routing;
- durable queues;
- consumer acknowledgements;
- publisher confirms;
- message redelivery;
- dead-letter exchanges;
- straightforward publish/subscribe communication;
- mature Java and Go client support.

Two major alternatives were considered:

- **Apache Kafka** — highly suitable for large-scale event streaming, durable event logs, replay, and very high-throughput data pipelines. However, the prototype primarily requires reliable business-event delivery, routing, retries, and failure handling rather than long-term event-stream storage or large-scale stream processing. Kafka would therefore introduce additional operational and conceptual complexity without using many of its main advantages.

- **NATS with JetStream** — offers lightweight, subject-based messaging with persistent streams, durable consumers, acknowledgements, redelivery, and replay. It could support the planned Saga workflows. However, handling messages that exhaust their delivery attempts typically requires processing JetStream advisories and implementing additional recovery or dead-letter handling, whereas RabbitMQ supports configurable dead-letter exchanges for routing failed messages. Together with its explicit exchange-to-queue bindings, this makes RabbitMQ a more direct fit for the prototype's business-event routing and failure-handling needs, without implying that JetStream is less reliable.

RabbitMQ therefore provides the best balance between reliability, routing flexibility, operational simplicity, and the requirements of the prototype.

### Transactional Outbox and implementation strategy

Publishing directly to RabbitMQ after a successful PostgreSQL commit would leave a **dual-write failure window**: a service could commit an order or payment update and crash before publishing its event. Publisher confirms cannot make these two independent operations atomic.

The Transactional Outbox closes this specific window by recording the outgoing event (or immutable publication job) **within the same local PostgreSQL transaction** as the corresponding business change. The transaction commits both records or neither. An asynchronous relay subsequently publishes the event to RabbitMQ and retries after interruptions.

Two established relay strategies were considered:

- **Polling Publisher:** reads pending event records or jobs from PostgreSQL and publishes them to RabbitMQ. This requires no transaction-log capture service and suits the prototype's modest event volume.
- **Transaction Log Tailing / Change Data Capture (CDC):** streams committed outbox changes from PostgreSQL's write-ahead log through additional tooling. This is a valid, potentially lower-latency approach, but introduces unnecessary infrastructure and operational complexity for the current prototype.

The services use the simplest suitable library-specific implementations rather than forcing identical frameworks:

- **Java:** Namastack manages transactional event persistence and polling-based RabbitMQ publication within the Spring Boot service.
- **Go:** River stores transactional event-publication jobs in PostgreSQL and executes them asynchronously; a dedicated worker publishes the **unchanged, versioned event envelope** and treats the job as successful only after appropriate RabbitMQ publisher-confirm and routing checks. River also serves its separately defined blockchain verification and recovery jobs.

**Best-effort post-commit publication** is rejected for these two critical services. Distributed **two-phase commit (2PC)** is not adopted because the selected RabbitMQ/PostgreSQL combination does not provide the required shared distributed transaction mechanism and would add substantial coordination complexity.

A broker-confirmed event might be published again if its relay fails before recording success. Consumers therefore persist the processed `eventId` and apply business updates in the **same local transaction**; payment-related consumers also check `paymentRevision` and business-key uniqueness. This yields at-least-once delivery with idempotent business effects, not an exactly-once transport guarantee.

This Outbox decision applies to the Order and Payment services in **Cycle 3**. The trusted delivery-completion simulator does not require a PostgreSQL outbox, and the future Cycle 4 Delivery and Tracking Service's publication durability is a separate implementation consideration.

## Consequences

Benefits include:

- loose coupling between Saga participants;
- no dedicated workflow-orchestrator service;
- explicit retry and dead-letter handling;
- flexible routing of domain events;
- straightforward integration with both Java and Go services;
- atomic persistence of PostgreSQL business-state updates and outgoing event records/jobs;
- durable retry of outgoing events when a service or RabbitMQ is temporarily unavailable.

Trade-offs include:

- the complete workflow is less visible than with orchestration;
- consumers must be idempotent;
- event contracts require versioning;
- compensating actions must be implemented explicitly;
- eventual consistency must be accepted;
- choreography becomes harder to manage if the number of participants and workflow branches increases;
- asynchronous relays add database records/jobs, background processing, operational monitoring, and publication latency;
- publisher crashes can cause duplicate deliveries even with confirms, so consumers must be transactionally idempotent;
- the Outbox does not make PostgreSQL atomic with blockchain transactions, nor does it permit database writes when PostgreSQL is unavailable;
- Cycle 4 delivery-event publishing is not automatically protected by the Order/Payment PostgreSQL outboxes.
