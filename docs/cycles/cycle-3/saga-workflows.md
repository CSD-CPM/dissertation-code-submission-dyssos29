# Cycle 3 — Saga Workflows and Event Contracts

## 1. Purpose and scope

This document defines the architecture and implementation requirements for the entire Cycle 3 — Messaging and Blockchain Payment. It specifies the Order–Payment choreography Saga, versioned domain-event contracts, EURC escrow rules, risk-based confirmation thresholds, wallet responsibilities, payout calculations, blockchain monitoring, and failure/recovery policies. Building on the Order Service workflow completed in Cycle 2, Cycle 3 implements RabbitMQ publishers and consumers, transactional event publication for the PostgreSQL-backed Order and Payment services, Payment Service persistence and payment APIs, the Solidity escrow contract and its tests, customer-authorized sponsored funding, and the settlement/refund integration.

The document is a design specification, not a statement that these components have already been implemented. Cycle 3 integration tests use a trusted delivery-completion simulator and a fixed courier payout wallet. Cycle 4 adds delivery and live tracking with one predefined test courier, with safe-L2 funding required before the courier begins delivery and real delivery-completion verification. Dynamic courier assignment, multi-courier dispatch, and dynamic payout-recipient binding are deferred to future work rather than implemented in Cycle 4. Other production-scale enhancements remain separate future work.

The system uses test assets on Base Sepolia. Customer orders are priced in EUR, and payments use Circle's test EURC ERC-20 token (six decimals; Base Sepolia address `0x808456652fdb597867f38412077A9182bf77359F`). The deployed test token's active ERC-3009 capabilities and EIP-712 domain must be verified before integration; no capability is assumed solely from the published address.

## 2. Participants and trust boundaries

| Participant | Responsibility |
|---|---|
| Order Service (Java) | Retains the authoritative pricing and order states (`PLACED`, `ACCEPTED`, `REJECTED`) implemented in Cycle 2. Cycle 3 adds Namastack transactional outbox publication, persisted payment-eligibility, financial-hold and final-payment-outcome projections derived from Payment events, and server-side restaurant action/hold guards. |
| Restaurant and Menu Service (Java) | Supplies the authoritative quotation already used by the Order Service. |
| Payment Service (Go; Cycle 3) | Implements payment persistence and APIs, per-order escrow terms, ERC-3009 authorization validation, operator-sponsored blockchain submission, on-chain confirmation/reconciliation, and Go-Ethereum/WebSocket/River monitoring. Uses River `InsertTx` to enqueue outgoing payment events atomically with their business-state changes and dedicated River workers to publish them to RabbitMQ. |
| RabbitMQ | Routes versioned JSON domain events through exchanges and queues using AMQP 0-9-1; acknowledges broker acceptance through publisher confirms. It does not invoke gRPC endpoints or participate in PostgreSQL transactions. |
| Circle EURC token contract (existing) | Circle-deployed ERC-20 token contract on Base Sepolia. Maintains EURC balances and executes transfers. Its ERC-3009 `receiveWithAuthorization` support, nonce handling and EIP-712 signing domain must be verified on the deployed test token before integration. |
| Platform escrow contract (Solidity; custom) | The single project-developed and deployed smart contract. Manages separate per-order escrows, ERC-3009-authorized funding, immutable recipient amounts, refunds, and multi-party settlement, with authorized-operator access control and mutually exclusive terminal outcomes. |
| Customer test wallet | Dedicated Base Sepolia test account connected to the Flutter Web customer application through a compatible browser wallet. Signs ERC-3009 EIP-712 authorizations off-chain without paying transaction gas. |
| Courier test wallet (Cycles 3–4) | Fixed Base Sepolia Ethereum address (`COURIER_PAYOUT_WALLET_ADDRESS`) used for the 10% courier share in both cycles; stored with each escrow before funding. In Cycle 4, the predefined test courier uses the corresponding payout address. The Payment Service never needs its private key. |
| Operator hot wallet | Platform-operated online signer used by the Payment Service to pay ETH gas for funding, refunds, and settlement. |
| Gas reserve wallet | Independently protected online-capable signer that automatically transfers test ETH to the operator; also receives 30% of platform EURC commission. |
| Treasury wallet | Offline-controlled commission recipient; receives 70% of platform EURC commission, with no private-key access from the Payment Service. |
| Delivery and Tracking Service (Cycle 4) | Supports one predefined test courier, receives native gRPC location updates from the Flutter Android courier application, and streams customer-visible tracking updates through WebSocket. Consumes `order.accepted`, `payment.escrow-safe`, and `payment.funding-suspended` to permit delivery commencement only after safe L2 funding, order acceptance, and absence of a financial hold; becomes the authoritative publisher of validated `delivery.completed`. No dynamic assignment or courier selection is implemented. |
| Trusted simulator (Cycle 3) | Publishes representative `delivery.completed` events for tests only, using restricted RabbitMQ producer credentials. No real courier delivery or assignment is performed in Cycle 3. |

The platform acts as the trusted blockchain operator (the on-chain execution authority) for escrow transactions. Its Go Payment Service uses a dedicated operator wallet to automatically sign and submit authorized transactions on Base Sepolia, including sponsored funding, settlement, and refunds. The operator is an on-chain authorization role exercised by the platform, not a separate business entity, payment recipient, or application administrator. The reserve and treasury wallets have distinct responsibilities and signing credentials that must remain isolated from the Payment Service's operator credentials.

## 3. Monetary policy and payout terms

The existing Order Service stores EUR minor units in `total_minor_units`. At the payment boundary:

`eurc_base_units = order_total_eur_cents * 10_000`.

Only exact integers are allowed; do not use floating-point financial arithmetic. The baseline settlement policy applies to the entire escrowed order amount:

| Destination | Share of total |
|---|---:|
| Restaurant | 75% |
| Courier | 10% |
| Platform commission | 15% |

The platform's 15% is subdivided: 70% treasury EURC, 30% gas reserve EURC. Calculate shares deterministically using integer flooring and allocate remainders as follows:

```text
restaurant = floor(total * 75 / 100)
courier = floor(total * 10 / 100)
platform = total - restaurant - courier
treasury = floor(platform * 70 / 100)
gas_reserve = platform - treasury
assert restaurant + courier + treasury + gas_reserve == total
```

For €20.00 = 20,000,000 EURC base units, distribute €15.00 restaurant, €2.00 courier, €2.10 treasury, and €0.90 gas reserve.

The 75/10/15 restaurant/courier/platform distribution is a literature-informed prototype payout policy. Reported restaurant commission practices in Li and Wang (2024) and Chan et al. (2023) inform the 75% restaurant share (25% retained for delivery and platform operations in this simplified model). The specific 10% courier / 15% platform subdivision is an explicit prototype assumption, not a payout ratio established by those papers. The 70/30 treasury/gas-reserve allocation is a separate, configurable experimental baseline inspired by the Retirement fund proposal in Jain et al. (2018), not an empirically optimized percentage. This simplification does not separately model delivery charges, tips, taxes, or variable courier pay.

### Fixed courier recipient — Cycles 3 and 4

A single dedicated courier test wallet receives the 10% courier allocation for every prototype settlement in Cycles 3 and 4. The Payment Service loads its public Base Sepolia address from `COURIER_PAYOUT_WALLET_ADDRESS` and validates it. On preparation, it persists the courier address and exact EURC amount per payment and binds both into the escrow's immutable payout terms before the customer signs the ERC-3009 authorization. Later configuration changes cannot redirect an already prepared escrow. The courier wallet has no escrow privileges; its private key is not accessible to the Payment Service.

**Cycle 4 uses one predefined test courier** rather than dynamically assigning couriers to orders. The predefined courier uses the fixed payout wallet already included in the escrow's immutable terms before customer authorization. This permits Flutter Android location streaming, customer live tracking, and verified delivery completion without introducing a courier-dispatch system or changing the funded escrow's payout recipient.

**Dynamic courier assignment is deferred to future work.** A production-oriented system supporting multiple couriers would need courier availability and dispatch logic, together with a secure way to specify the selected courier's payout address after the customer has funded escrow. Potential solutions include strictly controlled one-time recipient binding or a separate payout vault; neither is designed or implemented in Cycles 3 or 4.

**Settlement integrity:** The escrow details must be established before the customer signs the payment authorization. These include the customer's wallet address, EURC token, payment amount, escrow identifier, payout recipients and amounts (including the fixed prototype courier wallet), and refund destination. Once established, these details cannot be changed. In particular, the operator cannot modify the payout amounts or redirect funds to different recipients. The customer's ERC-3009 authorization specifies the sender (from), recipient (to), amount (value), validity period, and unique nonce. Since it does not directly include the order identifier or payout details, the escrow contract must associate the nonce with the correct escrow and verify this association before accepting the payment. The customer must also verify the escrow details before signing. In Cycle 3, the customer reviews these details in the Flutter Web application and signs through a compatible browser wallet (MetaMask), using a dedicated test account. The EIP-712 signature uses the EURC token contract's signing domain.

## 4. Restaurant visibility and acceptance gate

A restaurant may view, accept, or reject an order only after its EURC escrow funding has been verified in one sealed, canonical L2 block (`L2_INCLUDED`). The Order Service initially persists the order as `PLACED`, with funding eligibility set to false. On `payment.escrow-funded`, it records the confirmed eligibility and exposes the order to the restaurant.

The Order Service enforces this rule in both restaurant order listings and acceptance/rejection requests. If the Payment Service later suspends funding because of a suspected or verified reorganization, the Order Service revokes eligibility when it processes `payment.funding-suspended`. This asynchronous propagation is subject to the Outbox relay, queue delivery, and consumer-processing delays described in Section 18; it is not an instantaneous distributed lock. A `PLACED` order becomes unavailable for restaurant actions. An already `ACCEPTED` order retains its status but is marked with a financial hold; the platform must not silently undo the restaurant's acceptance. If escrow funding is successfully restored and verified after a blockchain reorganization, the Payment Service publishes another `payment.escrow-funded` event. The Order Service then processes this event to restore the order's funding eligibility and remove the funding-related hold, without clearing an unrelated terminal-payment suspension.

Consumers process events idempotently and use the payment revision (section 9) to reject stale or out-of-order eligibility updates. The existing order states (`PLACED`, `ACCEPTED`, `REJECTED`) remain unchanged; payment eligibility, financial hold, and final payment outcome are stored separately.

## 5. Risk-based blockchain confirmation policy

The platform applies progressively stronger confirmation requirements as additional participants become financially exposed. Confirmation levels are separate from the Payment Service business states.

| Business operation | Required blockchain assurance | Consequence |
|---|---|---|
| Restaurant visibility and acceptance | **`L2_INCLUDED` — one sealed canonical L2 block** | After successful funding receipt, matching canonical block, expected EURC amount and funded escrow state, the Payment Service emits `payment.escrow-funded`. The Order Service may permit restaurant acceptance. |
| Courier delivery commencement (**Cycle 4**) | **`L2_SAFE` — funding in safe L2 history** | After matching the funding transaction with canonical safe L2 history and escrow state, the Payment Service emits `payment.escrow-safe`. The predefined test courier may begin delivery only if the order is accepted and no financial hold is active. |
| Settlement/refund completion | **`L1_FINALIZED` — L1-backed finalized L2 history** | After verifying successful execution, canonical inclusion, finality and escrow outcome, the Payment Service records `SETTLED`/`REFUNDED` and emits the terminal event. |

**Fast restaurant acceptance.** Initially, `FUNDING_L2_CONFIRMATIONS=1`: the included block itself counts as the first confirmation. No additional L2 blocks or L1 finality are required. This minimizes checkout delay but exposes the accepted order to reorganization risk.

**Safer delivery commencement (Cycle 4).** The Payment Service obtains the Base Sepolia safe head using `eth_getBlockByNumber("safe", false)` and verifies that the funding transaction belongs to the corresponding canonical safe L2 history. The safe head can be checked once for all relevant pending escrows. The Delivery Service receives `payment.escrow-safe` and `order.accepted` independently and applies both idempotently, in either arrival order. The predefined courier is associated with the test workflow in advance, but must not begin delivery or send active-delivery location updates before both conditions are met and no financial hold exists. If food is ready earlier, delivery commencement waits. A safe L2 block provides stronger assurance but is not final and can still be affected by L1 reorganizations.

**Final payment outcomes.** Settlement or refund can be submitted promptly when its business conditions are satisfied, but neither operation is reported as completed until it reaches L1-backed finality. The Payment Service obtains the finalized L2 head through `eth_getBlockByNumber("finalized", false)` and verifies that each successful transaction remains on the corresponding canonical history. This differs from the Base-to-Ethereum withdrawal challenge period.

The Payment Service records confirmation levels (`L2_INCLUDED`, `L2_SAFE`, and `L1_FINALIZED`) and their supporting block evidence separately from business states. RPC support for `safe` and `finalized` tags must be verified on the selected Base Sepolia endpoint during integration. It continues monitoring nonfinal funding for reorganizations. A suspected or confirmed funding inconsistency causes a financial hold and recovery workflow (Section 13); previously accepted orders are not silently rolled back.

**Scope:** Cycle 3 implements blockchain monitoring, all three confirmation-level observations, the versioned `payment.escrow-safe` producer/contract for integration testing, and the settlement/refund finality checks. The Delivery Service consumer and safe-L2 delivery-commencement gate belong to Cycle 4. Cycle 3 settlement tests use the same fixed courier test wallet and a trusted delivery-completion simulator, without real courier delivery. Cycle 4 uses one predefined courier instead of implementing dynamic assignment. A Cycle 3 publication does not automatically persist in RabbitMQ for a future Cycle 4 consumer: that consumer must be bound before live use and obtain a current eligibility snapshot when necessary.

## 6. Successful sponsored-funding and settlement Saga

1. Customer submits an order. The Order Service gets the authoritative restaurant quotation and, in one PostgreSQL transaction, persists `PLACED` with payment eligibility unset and schedules the immutable `order.placed` event using Namastack Outbox. After commit, Namastack asynchronously publishes the saved event to RabbitMQ.

2. Payment Service consumes `order.placed` idempotently and creates one payment for that order, computes exact EURC base units, and fixes escrow recipients/payouts (including the Cycle 3 test courier address).

3. The Payment Service creates a unique escrow identifier and an ERC-3009 authorization nonce associated with the prepared escrow. It registers a new per-order record in the single deployed escrow contract, including the customer, required EURC amount, and predetermined payout recipients; it does not deploy a new contract for the order. These details cannot be modified after registration. The corresponding smart-contract function will be defined in C3-06.

4. The customer connects a dedicated test wallet to the Flutter Web customer application and retrieves the prepared escrow details through the Payment Service API. After verifying the payment terms, the customer signs an off-chain ERC-3009 EIP-712 `receiveWithAuthorization` message using a compatible browser wallet. The authorization specifies the customer address (`from`), escrow contract (`to`), exact EURC amount (`value`), unique nonce, and validity period.

5. Flutter Web submits the signed authorization through the authenticated Payment Service API, exposed via Envoy using gRPC-JSON transcoding. The Payment Service verifies the customer's ownership of the order, the signing wallet, the authorization's validity, and its association with the prepared escrow before initiating platform-sponsored funding. Customer private keys remain under the browser wallet's control and are never transmitted to the backend.

6. The Payment Service uses its operator wallet to submit one platform-sponsored transaction to the platform's escrow contract. That contract calls `receiveWithAuthorization` on Circle's existing EURC token contract, with the escrow as the authorized payee, and atomically records the funded per-order escrow. The customer does not pay ETH gas. No separate `approve` transaction or additional project-developed contract is required.

7. Go-Ethereum observes the escrow funding through the Alchemy WebSocket subscription or recovery query. The Payment Service verifies the successful receipt, token/escrow state, amount, nonce binding, canonical block, and **`L2_INCLUDED`**. In one PostgreSQL transaction, it persists `FUNDED` with confirmation information, advances `paymentRevision`, and uses River `InsertTx` to enqueue the immutable `payment.escrow-funded` publication job. A River worker publishes the event after commit.

8. Order Service consumes that event idempotently, updates its local funded eligibility, and only then permits restaurant acceptance/rejection.

9. Restaurant accepts; the Order Service atomically changes `PLACED → ACCEPTED` and records `order.accepted` through Namastack Outbox for publication after commit.

10. **Safe-funding checkpoint (independent of restaurant acceptance):** The Payment Service continues tracking funding and, once it verifies **`L2_SAFE`**, atomically records the updated confirmation evidence and enqueues `payment.escrow-safe` via River for post-commit publication as part of the Cycle 3 event contract/integration tests. This may happen before or after restaurant acceptance. In Cycle 4, the Delivery Service consumes this event and `order.accepted`, checks that no financial hold is active, and only then permits the predefined test courier to begin delivery. If preparation finishes earlier, delivery commencement waits for safe confirmation. A reorganization suspends eligibility (Section 13).

11. **Cycle 3 testing:** A restricted trusted simulator emits `delivery.completed` after acceptance; no real courier delivery is performed. This tests settlement using the fixed test courier payout wallet and does not exercise the Cycle 4 safe-L2 delivery-commencement gate. In Cycle 4, the predefined courier uses Flutter Android for native gRPC location streaming; the Delivery and Tracking Service supplies customer live tracking via WebSocket, verifies delivery completion, and emits the same event type after the commencement gate has been satisfied.

12. Payment Service requires both `order.accepted` and trusted `delivery.completed`, revalidates the currently canonical funded escrow, verifies there is no financial hold or conflicting refund/settlement, records `SETTLEMENT_PENDING`, and sends the operator-signed settlement transaction. Cycle 4 completion additionally requires that the safe-L2 delivery-commencement gate was satisfied before the predefined courier began delivery.

13. The contract performs the immutable 75/10/15 and 70/30 EURC allocations in one successful settlement transaction. The Payment Service observes inclusion but remains `SETTLEMENT_PENDING` until L1-backed finality.

14. Once Go-Ethereum verifies successful execution, canonical inclusion, escrow outcome and `L1_FINALIZED`, the Payment Service atomically stores `SETTLED` and enqueues the `payment.settled` event using River `InsertTx`. A separate River publication worker sends the event to RabbitMQ. River also supports durable follow-up and batched finality-head checks.

The recipients' EURC balances change when the L2 settlement executes; waiting for L1 finality delays the application's terminal declaration, not the actual transfer.

## 7. Rejection and refund Saga

1. Restaurant rejects a visible, funded `PLACED` order. The Order Service atomically persists `REJECTED` and records `order.rejected` through Namastack Outbox for post-commit publication.

2. The Payment Service consumes the event idempotently and verifies that the escrow is funded on the current canonical L2 chain, is not subject to a financial hold, and has not been settled or already refunded. It records REFUND_PENDING and immediately submits an operator-signed refund transaction, without waiting for the original funding transaction to reach L1-backed finality.

3. Escrow contract validates operator authorization, state, original payer and amount, then transfers the escrowed EURC back to the customer wallet. It prevents any later settlement.

4. Payment Service tracks the receipt and remains `REFUND_PENDING` until the refund reaches L1-backed finality.

5. Only then does it atomically store `REFUNDED` and enqueue `payment.refunded` via River `InsertTx`; the event is published after the database commit.

Refund is a new authorized on-chain transfer, not a rollback of the original funding. Once an escrow is `REFUNDED`, it cannot become `SETTLED`, and vice versa. Also, the refund can be executed before the original funding transaction reaches L1-backed finality, provided the escrow remains funded on the current canonical L2 chain. When the refund transaction subsequently reaches L1-backed finality, the preceding funding transaction is also finalized as part of the same canonical chain history. If a chain reorganization affects either transaction before finality, the Payment Service must reconcile the escrow state and the in-progress refund operation before proceeding; a rejected order remains `REJECTED` even if its refund is delayed.

## 8. Order state machine

The Order Service maintains three order states: `PLACED`, `ACCEPTED`, and `REJECTED`. Payment eligibility, financial holds, and final payment outcomes are tracked separately, allowing the platform to respond to blockchain events without changing the order's existing state.

| Current order state / condition | Input | Resulting order state | Additional rule |
|---|---|---|---|
| New | Successful checkout | `PLACED` | Funding eligibility false; no financial hold initially. |
| `PLACED` | `payment.escrow-funded` | `PLACED` | Funding eligibility true, if the event's payment revision is current. |
| `PLACED` (funded) | Restaurant accepts | `ACCEPTED` | Persist status and `order.accepted` atomically; Outbox publishes later. |
| `PLACED` (funded) | Restaurant rejects | `REJECTED` | Persist status and `order.rejected` atomically; Outbox publishes later. |
| `PLACED` (funded) | `payment.funding-suspended` | `PLACED` | Funding eligibility false; hide from restaurant action. |
| `ACCEPTED` | `payment.funding-suspended` | `ACCEPTED` | Keep accepted status; apply financial hold, notify restaurant and block dependent operations. |
| `PLACED` / `ACCEPTED` (suspended) | Fresh `payment.escrow-funded` after recovery | Unchanged | Restore eligibility and release the financial hold only after current funding verification. Courier delivery commencement still requires `L2_SAFE`. |
| `REJECTED` (refund unresolved) | `payment.funding-suspended` | `REJECTED` | Preserve rejection; track the financial exception and pause unsafe refund submissions until the escrow state is reconciled. |

No restaurant action is allowed while eligibility is false or a hold is active. There is no `ACCEPTED → REJECTED` transition or reverse transition. An unresolved financial exception is not a new order state. The Order Service also consumes terminal `payment.refunded` and `payment.settled` events to maintain its independent payment-outcome projection.

### Order state machine diagram

```mermaid
stateDiagram-v2
    direction LR
    [*] --> PLACED: Create order
    PLACED --> ACCEPTED: Restaurant accepts
    PLACED --> REJECTED: Restaurant rejects
    ACCEPTED --> [*]
    REJECTED --> [*]
```

*The diagram illustrates the three existing Order Service states and their permitted transitions. Restaurant acceptance or rejection is allowed only after escrow funding has been confirmed (`L2_INCLUDED`) and provided no financial hold is active. Funding eligibility and financial holds are maintained separately from the order state. If funding is suspended following a blockchain reorganization, an already accepted order remains `ACCEPTED`, while further processing is restricted until the issue is resolved. Similarly, a rejected order remains `REJECTED` while any refund-related issues are being resolved. Payment settlement and refund outcomes are tracked independently and do not introduce additional order states.*

## 9. Payment state and transaction-operation tracking

| Business state | Meaning |
|---|---|
| `FUNDING_PENDING` | Payment initialized, but no valid funding has met `L2_INCLUDED` |
| `FUNDED` | Escrow deposit accepted at `L2_INCLUDED`; stronger confirmation is tracked separately |
| `REFUND_PENDING` | Refund required/submitted, not yet L1-finalized |
| `REFUNDED` | Refund successful and L1-finalized |
| `SETTLEMENT_PENDING` | Settlement required/submitted, not yet L1-finalized |
| `SETTLED` | Settlement successful and L1-finalized |

Allowed main paths: `FUNDING_PENDING → FUNDED → SETTLEMENT_PENDING → SETTLED` or `FUNDING_PENDING → FUNDED → REFUND_PENDING → REFUNDED`. In the prototype, verified loss of previously confirmed funding preserves the Payment business status, invalidates the corresponding receipt evidence and applies a financial hold. Exceptional reversal to `FUNDING_PENDING` and automatic resolution of permanently lost funding are deferred to future production work; neither may reverse the restaurant's decision. If an operation is already `SETTLEMENT_PENDING` or `REFUND_PENDING`, hold that operation and reconcile its own transaction and escrow state before deciding whether any corrective transition or retry is safe. Do not blindly reset an in-progress terminal operation to `FUNDING_PENDING`. Uncertain observations first trigger a separate temporary financial hold; an unavailable receipt alone does not prove funding was lost.

If an ERC-3009 authorization expires, is invalid, or its funding transaction fails, the payment simply remains unfunded. This does not create a separate business outcome for the order. A new authorization may be requested only after the previous attempt has been checked and reconciled. The old authorization or funding attempt must no longer be usable, and the new nonce must be uniquely linked to the same prepared payment terms, unless a completely new escrow attempt is created. The customer must review the payment details again and sign a new authorization. The system must never allow two independent funding attempts to succeed for the same order. To support this safely, the Payment Service should store technical transaction details separately from business state. For example, it should track whether an authorization was prepared, submitted, used, expired, or failed, together with the transaction hash, block information, and finality observations. If there is a timeout or uncertainty from the RPC provider, the service must first reconcile the blockchain state and the escrow state before retrying any state-changing action.

**Persisted Saga facts:** The Payment Service records the first restaurant decision (UNDECIDED, ACCEPTED or REJECTED), its event identity and occurrence time, and independent delivery-completion evidence (delivery identity, event identity, occurrence time and producer) in a one-to-one Payment Saga state record. Each Payment receives an initial record in the same database transaction. Delivery evidence may arrive before the acceptance event; settlement still requires both facts. The first decision and delivery observation are not overwritten by duplicates or contradictory events. A separate conflict history references the Saga state and identifies the triggering event, reason, evidence and detection time. Contradictions block new financial execution; already-submitted operations still require reconciliation. Automated conflict investigation and administrative resolution are deferred to future production work.

The persisted decision and delivery facts establish whether a refund or settlement is required, without duplicating those facts in separate requirement flags. The relevant Payment state, transaction evidence and financial holds determine whether the required operation can be initiated or is already underway or completed.

Track the funding confirmation level (`L2_INCLUDED`, `L2_SAFE`, eventually `L1_FINALIZED`) independently of the business state, along with the supporting block number/hash and a monotonically increasing payment revision, explained below. Publish the revised events whenever funding eligibility is suspended or re-established; consumers ignore older revisions. Financial holds and unresolved incidents are separate operational records, not additional payment-business states. For delivery commencement in Cycle 4, `L2_SAFE` matters even while the payment remains `FUNDED`.

### Payment state machine diagram

```mermaid
stateDiagram-v2
    direction TB
    [*] --> FUNDING_PENDING: payment initialized
    FUNDING_PENDING --> FUNDED: verified funding / L2_INCLUDED (initial or recovered)
    FUNDED --> REFUND_PENDING: order.rejected
    FUNDED --> SETTLEMENT_PENDING: accepted + delivery.completed
    REFUND_PENDING --> REFUNDED: L1_FINALIZED
    SETTLEMENT_PENDING --> SETTLED: L1_FINALIZED
    REFUNDED --> [*]
    SETTLED --> [*]
    note right of FUNDING_PENDING
        Missing, expired, or invalid authorization: remain in `FUNDING_PENDING`; the order is not visible for restaurant action.
    end note
```

*Authorization expiry, submission timeouts, reverted transactions, and uncertain RPC outcomes are tracked separately from business state; they do not automatically produce new business states.*

**Payment revision:** Each payment maintains a monotonically increasing revision number (`paymentRevision`) that identifies the order of relevant changes to its published payment information. The Payment Service increments this number whenever it changes information that other services need to know, such as funding confirmation or suspension. The corresponding RabbitMQ events include this revision, allowing consuming services to identify and ignore outdated updates. Each consumer stores the latest revision it has processed for that payment and applies an incoming update only if its revision is newer. This mechanism, known as aggregate versioning for stale-event detection, helps maintain consistency when events arrive out of order or are delivered more than once.

## 10. Escrow state machine and invariants

The single custom escrow contract holds independently identified records for multiple orders. Each record follows the on-chain lifecycle:

`UNFUNDED -> FUNDED -> (SETTLED | REFUNDED)`.

One order does not require a new contract deployment. All per-order deposits and payouts are implemented by the same deployed escrow contract calling the existing EURC token contract.

The following rules define the security and consistency requirements that the escrow smart contract must enforce. They ensure that customer funds are transferred securely, payment terms cannot be changed after authorization, and each escrow can be settled or refunded only once.

- Funding transfers EURC and records the funded escrow atomically using `receiveWithAuthorization` inside the payee escrow contract. The EURC transfer and the escrow's funding record must be completed together. If either operation fails, the entire transaction is reverted.

- Verify signed `from`, `to`, `value`, nonce, validity bounds, and token domain; enforce the nonce-to-escrow binding and immutable escrow terms.

- Authorize settlement/refund only for the designated operator; enforce funded state and exactly one terminal outcome.

- Bind distribution recipient addresses and exact integer allocations before funding. Restrict all settlement transfers to those stored destinations and amounts.

- Refund pays the original customer and cannot be redirected.

- Ensure required token transfer operations succeed or revert; test for reentrancy and duplicate/replayed authorizations.

- Every escrow ledger remains independently identifiable and can be reconciled to its off-chain Payment record.

### Escrow state machine diagram

```mermaid
stateDiagram-v2
    direction LR
    [*] --> UNFUNDED: terms prepared / frozen
    UNFUNDED --> FUNDED: atomic ERC-3009 deposit
    FUNDED --> SETTLED: operator settles once
    FUNDED --> REFUNDED: operator refunds once
    SETTLED --> [*]
    REFUNDED --> [*]
    note right of FUNDED
        Exactly one final outcome.
        Stored payout recipients and amounts
        cannot be changed by the operator.
    end note
```

*The escrow contract updates its state as soon as the transaction executes successfully on Base Sepolia L2. However, the Payment Service waits until the settlement or refund reaches L1-backed finality before marking the payment as completed and publishing the corresponding event.*

## 11. Smart-contract architecture

### 11.1 Contract inventory and development scope

The Cycle 3 blockchain payment workflow interacts with two application-level smart contracts deployed on Base Sepolia, but the project implements and deploys only one custom smart contract. The other contract is Circle's existing EURC token, which the platform uses rather than redeploying.

| Contract | Ownership / deployment | Responsibility |
|---|---|---|
| **Circle EURC ERC-20 token contract** | Existing third-party token contract deployed by Circle; not developed or redeployed by the project. | Maintains EURC balances, executes token transfers and, if supported by the deployed Base Sepolia token, verifies ERC-3009 authorizations using the EURC EIP-712 domain and authorization nonces. |
| **Platform EURC escrow contract** | One custom Solidity contract, developed and tested with Foundry and deployed once for the prototype. | Maintains a separate escrow record for each order, enforces immutable payout terms, receives authorized EURC funding, and permits exactly one authorized refund or multi-party settlement for a funded escrow. |

The platform uses two smart contracts for its blockchain payment workflow: Circle's existing EURC token contract and the custom escrow contract developed by this project. Only the escrow contract needs to be implemented and deployed by the project. It manages all orders through separate escrow records, so there is no need to deploy additional contracts for individual orders, token management, refunds, or settlements.

### 11.2 One escrow contract, multiple orders

The custom escrow contract stores multiple independently identified order escrows. Creating an order prepares a new escrow record inside the same deployed contract; it does not deploy a new contract instance. Each record identifies the escrow/order, original customer and refund address, EURC token and exact amount, payout recipients and their fixed allocations, and the escrow state. The stored allocation includes the fixed prototype courier test wallet, used in both Cycles 3 and 4.

Before the customer signs, the Payment Service prepares the escrow terms and the platform registers them on-chain. The terms cannot subsequently be modified by the operator. The customer reviews them before providing an off-chain ERC-3009 signature. The ERC-3009 signature commits to `from`, `to`, `value`, authorization validity and nonce—not directly to the order identifier or the recipient breakdown. Therefore, the custom escrow must bind the authorization nonce to the correct prepared escrow and check that binding before funding it.

Every escrow follows the on-chain lifecycle:

`UNFUNDED → FUNDED → (SETTLED | REFUNDED)`

An order may be funded once and then settled once or refunded once, never both. The contract restricts privileged settlement/refund functions to the platform operator and transfers only the recipient amounts already fixed for that escrow. Its invariant and state-machine details appear in Section 10.

### 11.3 Smart-contract interaction diagram

The diagram separates off-chain authorization and transaction submission, on-chain contract calls, and EURC balance changes. The two smart contracts are explicitly grouped under Base Sepolia. Solidity contracts are shown separately from ordinary wallets/accounts.

```mermaid
flowchart TB
    subgraph Client["Customer client - off-chain"]
        Web["Flutter Web customer application"]
        Wallet["MetaMask / customer test wallet"]
    end

    subgraph Services["Platform backend - off-chain"]
        Order["Order Service"]
        MQ["RabbitMQ - Saga events"]
        Pay["Go Payment Service - Go-Ethereum"]
        OrderDB["PostgreSQL - Order data and Namastack outbox"]
        DB["PostgreSQL - Payment data and River jobs"]
        Operator["Operator hot wallet - ETH gas signer"]
    end

    subgraph Access["Managed blockchain access"]
        RPC["Alchemy Base Sepolia - HTTPS RPC / WebSockets"]
    end

    subgraph Blockchain["Base Sepolia - TWO smart contracts"]
        Escrow["1. Custom EURC escrow contract - one deployment, per-order records"]
        Token["2. Existing Circle EURC token contract - balances / ERC-3009"]
    end

    subgraph Recipients["Payout wallets - accounts, NOT contracts"]
        RestaurantWallet["Restaurant - 75% EURC"]
        CourierWallet["Fixed courier wallet - 10% EURC (C3)"]
        TreasuryWallet["Cold treasury - 10.5% EURC"]
        ReserveWallet["Gas reserve - 4.5% EURC + ETH reserve"]
    end

    Web -->|"Create order"| Order
    Order -->|"Atomic order update + outbox record"| OrderDB
    OrderDB -->|"Namastack relay: confirmed domain events"| MQ
    MQ -->|"Order / delivery events"| Pay
    Pay -->|"Atomic payment update + publication job"| DB
    DB -->|"River worker: confirmed domain events"| MQ
    Web -->|"Request EURC EIP-712 signature"| Wallet
    Wallet -->|"Signed ERC-3009 authorization"| Web
    Web -->|"Submit authorization via Envoy"| Pay
    Pay <-->|"Payment records, durable River jobs"| DB
    Pay -->|"Request operator signature"| Operator
    Operator -->|"Signed transaction"| Pay
    Pay -->|"Broadcast transaction / verify chain"| RPC
    RPC -->|"Prepared escrow / funding / refund / settlement tx"| Escrow
    RPC -.->|"Escrow logs, removed logs and block queries"| Pay
    Escrow -->|"Funding: receiveWithAuthorization; refund/settle: transfer"| Token
    Token -.->|"Funding result: debit customer, credit escrow EURC balance"| Escrow
    Token -.->|"Refund: credit original customer"| Wallet
    Token -.->|"Settlement: 75%"| RestaurantWallet
    Token -.->|"Settlement: 10%"| CourierWallet
    Token -.->|"Settlement: 10.5%"| TreasuryWallet
    Token -.->|"Settlement: 4.5%"| ReserveWallet
    ReserveWallet -->|"Automatic test-ETH top-up"| Operator
```

**Diagram conventions:** Solid arrows represent API requests, local database updates, asynchronous event relay, blockchain transaction submissions, or smart-contract function calls. The Order Service's Namastack outbox and the Payment Service's River publication jobs are committed with their respective business records; the relay arrows denote later RabbitMQ publication, not part of the database transaction. Dotted arrows represent blockchain notifications or changes in EURC token balances resulting from smart-contract operations. These changes do not require additional transactions from the recipients.

The percentages shown on the settlement arrows represent shares of the total order amount. The treasury receives 10.5% and the gas reserve receives 4.5%, together accounting for the platform's 15% commission.

The customer's wallet appears in both the funding and refund processes because the same wallet signs the payment authorization and receives the EURC refund if the order is rejected.

### 11.4 How the two contracts work together

**Escrow preparation.** The Order Service persists the authoritative order amount in EUR cents along with `order.placed` in one transaction; Namastack publishes the event asynchronously. The Payment Service calculates the exact EURC base units, fixes recipient addresses and integer allocations, and registers one new order escrow inside the already-deployed custom contract. The initial registration is an operator-signed blockchain operation; it does not fund escrow.

Customer authorization and sponsored funding. The customer verifies the prepared terms in Flutter Web and signs ERC-3009 typed data in MetaMask. The EURC token's EIP-712 domain is used for that signature. The signature is sent to the Payment Service; the customer's private key is not shared. The Payment Service validates the authorization and submits an operator-signed, ETH-gas-sponsored transaction to the custom escrow contract through Alchemy's RPC. The escrow checks the nonce-to-escrow binding, calls `receiveWithAuthorization` on Circle's EURC token contract, and records the funded escrow atomically with the token transfer. This changes the EURC token ledger so that the escrow contract's address holds the deposited tokens. No customer-paid ETH transaction or separate ERC-20 `approve` transaction is needed.

**Refund.** When a funded order is rejected, the operator calls the refund function of the **custom escrow contract**. That contract checks the escrow state and instructs **the EURC token contract** to transfer the entire escrowed amount to the original customer's wallet. The escrow becomes `REFUNDED` on-chain and can never be settled. The Payment Service declares the refund complete only after `L1_FINALIZED`.

**Settlement.** After an accepted order's trusted `delivery.completed` event and the applicable financial checks, the operator calls the settlement function of the **custom escrow contract**. That contract verifies the stored payout terms and calls **the EURC token contract** to transfer the recorded restaurant, courier, treasury and reserve amounts. The four ERC-20 transfers take place within one settlement transaction; if a required transfer fails, the settlement transaction reverts. The escrow becomes `SETTLED` and can never be refunded. The Payment Service declares settlement complete only after `L1_FINALIZED`.

**Monitoring and confirmations.** Go-Ethereum receives escrow-log notifications through Alchemy WebSockets, including `removed: true` when reported for reorganization-affected logs. The Payment Service uses HTTPS RPC to verify receipts, the canonical chain, escrow state, and the `safe` and `finalized` L2 heads. River, backed by the existing PostgreSQL, schedules durable recovery and batched confirmation checks. Separate River publication jobs persist each outgoing payment domain event atomically with the corresponding payment-state update and relay it to RabbitMQ after commit. Funding at `L2_INCLUDED` enables restaurant processing; `L2_SAFE` permits the predefined courier to begin delivery in Cycle 4; finalized settlement/refund transactions permit terminal payment outcomes. These checks are performed off-chain, not by adding a third smart contract.

**Wallet and gas flows**: The customer, restaurant, fixed courier, operator, gas reserve and treasury are accounts/addresses, not new smart contracts. EURC transfers are recorded by the token contract; ETH gas is paid by the operator wallet. The separate gas reserve replenishes the operator with test ETH and receives its allocated EURC commission. The treasury receives its EURC commission without making its private key available to the Payment Service. These wallets do not change the two-contract application design.

### 11.5 Scope boundary and integration prerequisite

The prototype implements one escrow contract in Solidity and uses one pre-existing EURC token contract. It does not create a contract per order or implement a separate factory, refund contract, settlement contract, or payout vault. The fixed courier payout recipient is known before funding and is used throughout Cycles 3 and 4. Dynamic assignment of different couriers—and any accompanying dynamic payout-recipient strategy—is deferred to future work, not part of the prototype's two-contract design.

Before integrating sponsored funding, verify the actual Base Sepolia EURC deployment supports the required ERC-3009 `receiveWithAuthorization` entry point, signature validation behavior and EIP-712 signing domain. The published token address or its ERC-20 compatibility alone is not proof of these capabilities. If they are absent, the funding design must be reconsidered rather than described as working.

## 12. Blockchain monitoring and recovery

The Payment Service uses Go-Ethereum with Alchemy Base Sepolia WebSocket (`wss`) subscriptions to receive escrow contract logs and `removed: true` log notifications when a reorganization is reported. It uses Alchemy HTTPS Ethereum JSON-RPC for independent receipt, block, escrow-state, `safe`-head and `finalized`-head verification. WebSockets replace Alchemy Custom Webhooks as the prototype's primary notification mechanism; they do not provide guaranteed replay or finality by themselves.

If the WebSocket connection is lost, the Payment Service automatically reconnects and retrieves missed blockchain events using Go-Ethereum's `FilterLogs` method. It stores the last successfully processed block number and hash in PostgreSQL so that it knows where recovery should begin. The historical query includes a small number of previously processed blocks to detect possible blockchain reorganizations. To avoid missing new events that arrive while this query is running, the Payment Service first establishes a new WebSocket subscription and temporarily buffers incoming notifications. Once historical recovery is complete, it processes the buffered notifications and resumes normal operation. All recovered events are processed idempotently to prevent duplicate payment operations. The Payment Service also rechecks its previously submitted transactions to ensure their recorded outcomes remain consistent with the canonical blockchain.

River runs background blockchain verification and recovery tasks within the Go Payment Service, using PostgreSQL to store them persistently. It also runs a separate event-publication job type for sending already-recorded payment domain events to RabbitMQ; these publication jobs are transactionally enqueued using `InsertTx` with the payment update, without repeating any blockchain operation when a publish attempt is retried. This allows unfinished tasks to resume after service restarts and supports automatic retries when blockchain verification cannot be completed immediately. Prefer one batched job that queries the `safe` L2 head once for all funding transactions awaiting safe confirmation, and the `finalized` L2 head once for all pending settlements/refunds. A head-number comparison alone is not sufficient: verify each relevant receipt against the corresponding canonical block hash and expected escrow result. Unresolved checks are rescheduled rather than considered payment failures.

WebSocket log events, River jobs and RabbitMQ messages may all be delivered or processed more than once. Persist idempotency and perform business-state transitions only after verified chain evidence. Keep transaction-submission uncertainty separate from terminal payment outcomes; reconcile before broadcasting an alternative transaction. An RPC outage or an unresolved chain observation must not permit courier delivery commencement or settlement while a financial hold is active.


## 13. Failure, compensation, and recovery

This section describes how the platform handles failures and maintains consistency across the Order Service, Payment Service, RabbitMQ, and blockchain. The recovery procedures are organized into three categories: technical failures, business recovery, and consistency safeguards.

### Technical failures and blockchain recovery

The following table describes how the Payment Service handles transaction failures, uncertain blockchain outcomes, reorganizations, and insufficient gas funds.

| Condition | Expected response |
|---|---|
| Missing, invalid, expired, or reused funding authorization; reverted funding transaction | Keep the payment `FUNDING_PENDING` and prevent restaurant actions. Before requesting a new authorization, verify the previous funding attempt's outcome and ensure that the escrow cannot be funded twice. |
| Transaction submission times out or has an uncertain outcome | Persist the unresolved operation and verify its transaction hash, nonce, and on-chain state before attempting another submission. |
| Suspected funding reorganization or missing transaction receipt | Temporarily suspend payment-dependent operations and verify canonical blockchain history. Publish `payment.funding-suspended` when previously granted funding eligibility can no longer be trusted. A missing receipt alone does not prove permanent failure. |
| Funding reorganization confirmed | If funding was re-included in another canonical block, update the transaction evidence and restore eligibility when appropriate. If funding is genuinely absent, revoke eligibility and initiate recovery. Preserve the Payment business status and maintain the hold. Exceptional business-state reversal and automatic resolution of permanent funding loss are future production enhancements. |
| Settlement or refund transaction fails or is affected by a reorganization | Keep the operation unresolved until the canonical transaction and escrow state are verified. Retry only when safe, and never publish a successful terminal payment event prematurely. |
| Insufficient operator ETH or depleted gas reserve | Preserve pending operations, attempt automatic ETH replenishment within configured limits, and generate alerts. Pause blockchain submissions safely when sufficient ETH is unavailable. |

### Business recovery and compensation

The following table describes how the platform responds when blockchain failures affect orders that restaurants have already accepted or rejected. These procedures preserve the existing order states and prevent further financial losses.

| Condition | Expected response |
|---|---|
| Funding lost after restaurant acceptance | Preserve `ACCEPTED`, apply a financial hold, suspend further fulfilment and settlement, notify the restaurant, and attempt safe re-funding. Escalate unresolved cases for administrative resolution. |
| Funding lost after restaurant rejection or during refund processing | Preserve `REJECTED` and reconcile the escrow and refund transaction. Do not request new customer funding merely to issue a refund. If no customer funds were ultimately debited, no on-chain refund is required. |
| Unresolved financial exception | Preserve the existing order state, maintain the financial hold, prevent unsafe operations, and escalate cases that cannot be resolved automatically. |

### Consistency safeguards

The following table describes the safeguards that prevent duplicate operations, incorrect event processing, and inconsistencies between services.

| Condition | Expected response |
|---|---|
| Duplicate or out-of-order Saga events | Within the consuming service's own PostgreSQL transaction, atomically record the processed `eventId` and resulting business update. Enforce one payment per order and use payment revisions to prevent outdated events from changing funding eligibility. Acknowledge only after commit. |
| Delivery completion received before acceptance or while settlement conditions are invalid | Do not initiate settlement until restaurant acceptance, trusted delivery completion, valid escrow funding, and the absence of financial holds or conflicting operations have been verified. |
| Conflicting settlement and refund requests | Enforce database-level operation uniqueness and smart-contract state restrictions so that each funded escrow can be settled or refunded only once. |
| RabbitMQ publication fails after the business transaction commits | The Namastack outbox record or River publication job remains durable and is retried with the same `eventId`. Mark publication successful only after broker confirmation and applicable routing checks. If acknowledgment of a successful publish is lost, redelivery is possible and consumers must deduplicate it. |

### Funding reorganization — technical recovery

1. A WebSocket escrow log with `removed: true`, a block-hash mismatch, or an unresolved receipt triggers reconciliation. These signals do not, by themselves, prove permanent funding failure. The Payment Service places dependent actions on hold, persists the observation, and notifies the Order Service through `payment.funding-suspended` if eligibility had previously been granted. The Delivery Service also consumes this event in Cycle 4.
2. Query the canonical transaction receipt, relevant block hash and escrow contract state via Go-Ethereum and HTTPS JSON-RPC. Check whether the original transaction was re-included in a different block, remains pending/uncertain, or is genuinely absent from the current canonical escrow state.
3. **Re-included and correctly funded:** update receipt/block evidence and return to normal processing once the required L2 inclusion check passes. Emit a new revision of `payment.escrow-funded`; check `L2_SAFE` again before emitting `payment.escrow-safe` for Cycle 4.
4. **Uncertain:** keep the hold, persist outstanding attempts, and use River to retry verification with backoff. Do not create a second funding transaction merely because an RPC query failed.
5. **Confirmed unfunded:** correct the stored payment and confirmation information subject to any pending refund/settlement operation, keep eligibility revoked, and attempt safe forward recovery. Check whether the original signed attempt can still execute, using on-chain escrow and ERC-3009 nonce state. Reuse/rebroadcast only when safe; otherwise request a new authorization after establishing that the prior attempt cannot also fund the order. The contract must not permit two successful deposits for the same escrow.

### Funding reorganization — already accepted order

If the restaurant already accepted the order, the Order Service keeps `ACCEPTED`, records a financial hold, and informs the restaurant that payment recovery is required. During the hold, the platform must not allow the predefined courier to begin or continue delivery, continue automated fulfilment, or submit settlement. The Payment Service first tries to restore funding; the prototype does not automatically reverse its business state. A recovered `L2_INCLUDED` event can release the financial hold, but courier delivery commencement still waits for `L2_SAFE`.

If funding cannot be restored, keep an unresolved financial exception for administrative resolution. If preparation has not begun, the restaurant may be instructed not to proceed; if food has already been prepared, a future platform compensation policy may require separate reimbursement. Do not silently switch `ACCEPTED` to `REJECTED`, fabricate an escrow refund, or assume the restaurant's real-world work can be reversed. Automated business cancellation and reimbursement are not implemented in Cycle 3.

### Funding reorganization — rejected order or pending payout/refund

A restaurant rejection remains `REJECTED` even if funding or a refund transaction is reorganized. First determine whether the customer actually lost EURC on the current canonical chain and whether the escrow holds any funds. If the original funding has genuinely disappeared and the customer retains the EURC, do not request a new funding authorization merely to refund the customer. Record that no on-chain refund is currently possible or required, and continue monitoring uncertain earlier funding attempts so that a later canonical deposit is refunded rather than stranded. Do not emit `payment.refunded` unless a real refund has reached `L1_FINALIZED`; unresolved business/payment outcomes are recorded as exceptions without inventing a new order state. No automatic restaurant-decision reversal is introduced.

If a refund or settlement was already submitted when the reorganization occurred, check the **specific operation's** receipt, block hash, escrow state and terminal outcome. The payment remains pending or otherwise unresolved until the canonical result is known; only then is a safe retry or terminal-state update permitted. An old log or a failed RPC call must not trigger a second payment blindly.

A safe L2 block reduces, but does not eliminate, the risk that funding is reorganized after the predefined courier begins delivery. If a later reorganization affects an order already being delivered, suspend further activity where safe and feasible, and escalate any real-world courier loss for administrative handling; completed delivery work cannot be undone.

No real-world delivery confirmation or abandonment/expiry compensation is implemented in Cycle 3. The PostgreSQL/RabbitMQ dual-write window is addressed by the adopted Transactional Outbox for Order and Payment events; separate blockchain/database atomicity and asynchronous event-consumption delays remain limitations.

## 14. Retirement fund-inspired wallet and gas management

The platform's wallet architecture is adapted from the three-tier Retirement fund model proposed by Jain et al. (2018). The original model uses a hot wallet for everyday transactions, a cold checking wallet to replenish it, and a cold savings wallet to protect accumulated funds.

Our implementation follows the same principle, using an operator wallet for blockchain transactions, a gas reserve wallet to replenish the operator, and a cold treasury wallet to store platform commissions. However, unlike the original model, our gas reserve supports automatic transactions and manages two different assets: ETH for transaction fees and EURC for commission revenue.

The platform's EURC commissions are divided between the treasury (70%) and the gas reserve (30%). The gas reserve holds ETH separately to fund transaction fees, while automated EURC-to-ETH conversion remains a potential production enhancement. Each wallet has a distinct responsibility, with independently protected signing credentials.

### Wallet architecture diagram

```mermaid
flowchart LR
    T["<b>Treasury Cold Wallet</b><br/>Receives 70% of platform commissions in EURC<br/>Stores accumulated platform revenue"]
    R["<b>Gas Reserve Wallet</b><br/>Receives 30% of platform commissions in EURC<br/>Holds ETH for gas replenishment"]
    O["<b>Operator Hot Wallet</b><br/>Signs blockchain transactions<br/>Maintains a limited ETH balance"]
    R -->|"Automatic ETH replenishment"| O
```

- **Operator hot wallet:** online protected signer; maintain a limited ETH balance sufficient for transaction fees, with automatic replenishment from the gas reserve. Pay gas for sponsored funding, settlement and refund. Never hold customer EURC or accumulated commissions.

- **Gas reserve wallet:** A separately protected wallet that automatically replenishes the operator's ETH balance when it falls below a configured minimum. Replenishment is subject to transfer limits, safeguards against duplicate transactions, and monitoring alerts. The wallet also receives 30% of the platform's EURC commissions, allocated to financing blockchain transaction fees. During the prototype, ETH is obtained separately from Base Sepolia faucets, while converting accumulated EURC commissions into ETH is considered a potential production enhancement.

- **Treasury cold wallet:** holds the other 70% of platform commissions as EURC; receives funds using public address without online private-key use. Its secret key is not loaded into the Payment Service or gas-funding worker.

- **Source of test ETH:** Base Sepolia faucet funds the reserve initially and occasionally thereafter; no automatic EURC-to-ETH conversion in the prototype.

- **Service separation:** Reserve signer should be isolated from operator signer with independent credentials and access boundaries; merely generating two keystores under the same unrestricted process does not establish isolation.

The 70/30 split is a configurable design baseline, not a published optimal parameter. Abnormally rapid ETH consumption triggers monitoring; reserve depletion is not by itself proof of malicious activity.

The following diagram illustrates how the platform's wallets interact with the Payment Service, the EURC escrow smart contract, and the other payment participants. It shows the customer-authorized, platform-sponsored escrow funding process, the distribution of EURC during settlement, the alternative refund path, and the automatic replenishment of the operator wallet's ETH balance from the gas reserve.

### Detailed Wallet Architecture and Blockchain Payment Flows

```mermaid
flowchart TB
    Customer["Customer test wallet<br/>Off-chain ERC-3009 authorization"]
    Payment["Go Payment Service<br/>Validates and sponsors transactions"]
    Operator["Operator hot wallet<br/>Signs funding, refund, settlement · spends ETH"]
    Faucet["Base Sepolia faucet<br/>Source of test ETH"]
    Reserve["Operational gas reserve wallet<br/>Separate signer · receives EURC and holds ETH"]
    Escrow["EURC escrow smart contract<br/>Holds customer tokens until final outcome"]
    Restaurant["Restaurant wallet<br/>75% of order in EURC"]
    Courier["Fixed courier test wallet<br/>10% of order in EURC"]
    Treasury["Cold platform treasury wallet<br/>70% of platform commission in EURC"]
    Customer -->|"Signed EIP-712 authorization"| Payment
    Payment -->|"Uses protected operator key"| Operator
    Operator -->|"Sponsored funding / settlement / refund"| Escrow
    Customer -.->|"EURC transferred to escrow via ERC-3009"| Escrow
    Faucet -->|"Manual test-ETH funding"| Reserve
    Reserve -->|"Automatic test-ETH top-ups"| Operator
    Escrow -->|"75% EURC at settlement"| Restaurant
    Escrow -->|"10% EURC at settlement"| Courier
    Escrow -->|"10.5% EURC at settlement"| Treasury
    Escrow -->|"4.5% EURC at settlement"| Reserve
    Escrow -.->|"Alternative: full EURC refund"| Customer
```

*The treasury and reserve receive **EURC commissions**, but only **ETH** pays operator transaction gas. The reserve does not convert EURC to ETH in Cycle 3. Dashed lines denote conditional or authorization-backed flows, not a second simultaneous payout. In a refund, the settlement distributions do not occur.*

## 15. Delivery-completion boundary

**Cycle 3:** A restricted trusted simulator publishes `delivery.completed` for integration tests after acceptance. The Payment Service verifies that the escrow is currently funded on the canonical chain, that no financial hold exists, and that no prior refund/settlement is underway. No courier performs delivery in Cycle 3, so the Cycle 4 safe-L2 delivery-commencement gate is not exercised by this simulator. The fixed courier test wallet receives its share during simulated settlement; this is not compensation to a real courier or proof of delivery.

**Cycle 4:** The Delivery and Tracking Service supports one predefined test courier, associated with the existing fixed payout wallet; it does not select, dispatch, or dynamically assign couriers. Before that courier may begin delivery, the Delivery Service must have processed both `order.accepted` and `payment.escrow-safe`, observe no active funding suspension or financial hold, and confirm that the courier is authorized for the test workflow. It processes eligibility events idempotently and by payment revision. The courier's Flutter Android application streams location updates to the Delivery Service using native gRPC, and the customer receives live tracking through WebSocket. The Delivery Service becomes the authoritative `delivery.completed` publisher after applying its verification policy. The preferred preliminary delivery-confirmation method is an explicit courier completion action combined with server-side GPS proximity/accuracy/freshness checks; final thresholds, spoofing mitigation, exception/dispute handling and comparative justification are decided in Cycle 4. The Payment Service must not require GPS coordinates or a confirmation method in the `delivery.completed` event contract; verification remains the Delivery Service's responsibility.

RabbitMQ credentials/exchange publish permissions must distinguish trusted simulator/test usage from production publishers. A JSON `producer` string is for traceability, not sufficient authentication.

## 16. Event catalogue and ownership

| Routing key / `eventType` | Producer | Consumer | Emission condition |
|---|---|---|---|
| `order.placed` | `order-service` | `payment-service` | Order successfully persisted. |
| `payment.escrow-funded` | `payment-service` | `order-service` | Initial or restored funding meets `L2_INCLUDED`; consumer enables eligibility if revision is current. |
| `payment.funding-suspended` | `payment-service` | `order-service` (C3); `delivery-tracking-service` (C4) | Previously granted funding eligibility becomes untrustworthy because of a suspected or verified chain inconsistency; consumers apply a financial hold and revoke eligibility. |
| `payment.escrow-safe` | `payment-service` (C3 producer/event tests) | `delivery-tracking-service` (C4 consumer) | Funding reaches verified `L2_SAFE`; enables the payment-confirmation condition for delivery commencement by the predefined courier. Cycle 3 validates publication; Cycle 4 implements the real consumer and commencement gate. |
| `order.accepted` | `order-service` | `payment-service` (C3); `delivery-tracking-service` (C4) | Funded order accepted. |
| `order.rejected` | `order-service` | `payment-service` | Funded order rejected. |
| `delivery.completed` | `delivery-test-simulator` (C3), `delivery-tracking-service` (C4) | `payment-service` | Trusted delivery completion confirmed/simulated. |
| `payment.refund-suspended` | `payment-service` | `order-service` (C3-05) | Previously observed nonfinal refund receipt invalidated; refund remains unresolved. |
| `payment.settlement-suspended` | `payment-service` | `order-service` (C3-05) | Previously observed nonfinal settlement receipt invalidated; settlement remains unresolved. |
| `payment.refunded` | `payment-service` | `order-service` | Refund successful and `L1_FINALIZED`. |
| `payment.settled` | `payment-service` | `order-service` | Settlement successful and `L1_FINALIZED`. |

All seven Payment-owned financial events carry the relevant payment/order identifiers and a monotonically increasing `paymentRevision`. Each consuming service persists the latest revision for the event stream it actually consumes and ignores older updates; the Order Service uses funded/suspended events, while the Cycle 4 Delivery Service uses safe confirmations to gate delivery commencement. `eventVersion` in the shared envelope remains the JSON Schema version, not this business revision. Terminal-payment suspension/completion revisions are tracked separately from funding eligibility; consumers must not discard a relevant funding update merely because a newer terminal event arrived. A recovered funding event has a new event ID and a newer revision; likewise, the safe event must be emitted again if safe status is restored after suspension.

Because RabbitMQ queues retain messages only under the configured bindings and queue lifecycle, a `payment.escrow-safe` event published for Cycle 3 tests is not automatically replayed to a new Cycle 4 consumer. When enabling the Cycle 4 delivery-commencement gate, bind the Delivery Service queue before live events and obtain a current Payment Service eligibility snapshot for any pre-existing active orders. This is a Cycle 4 integration requirement, not an additional Cycle 3 monitoring service.

The Order and Payment services record each outgoing domain-event publication atomically with the associated PostgreSQL business-state change through their respective Namastack Outbox and River implementations. Relays may publish later and may retry the same event ID; this does not change the event ownership, routing keys, or schema contracts. ERC-3009 authorization handling, transaction signing, gas replenishment, and routine blockchain confirmation checks are internal Payment Service operations, not RabbitMQ Saga events. The Payment Service publishes `payment.refunded` and `payment.settled` only after L1-backed finality; the Order Service records their outcomes separately from the order status.

## 17. Event envelope and versioning

Every RabbitMQ event is a UTF-8 JSON object using `Content-Type: application/json` and the shared envelope:

| Property | Interpretation |
|---|---|
| `eventId` | UUID for an individual business event; use persistent deduplication. |
| `eventType` | Stable routing name (e.g. `payment.escrow-funded`). |
| `eventVersion` | Schema contract version (initially 1), not order or DB entity version. |
| `occurredAt` | UTC timestamp recorded when the business event is created within its originating transaction; it is not the later RabbitMQ publication time. |
| `correlationId` | Identifies the Saga to which the event belongs. The `orderId` is used to correlate events across the Order, Payment, and Delivery services. This is separate from the request ID used for tracing individual client requests. |
| `aggregateId` | ID of the emitting service's aggregate: Order ID for order events; Payment ID for payment events; Delivery ID for delivery events. |
| `producer` | Service name for observability; not trusted as proof of publisher identity. |
| `payload` | Event-specific data validated against its own Draft 2020-12 JSON Schema. |

Each domain-event type has its own JSON Schema, stored under `contracts/events/v1/`. All events use the same envelope structure, while their payloads contain the information specific to each event. Outbox retries reuse the same serialized envelope and `eventId`; a newly produced event for an actual later business-state change receives a new ID.

Event schemas are versioned to maintain compatibility as the system evolves. Changes that break compatibility require a new schema version, while adding optional fields generally does not.

Funding-confirmation and suspension payloads include `paymentRevision` to order changes to a payment's funding eligibility across services. This is different from `eventVersion`, which identifies the JSON Schema version. Each consumer stores and compares revisions for the payment events it handles, so an old `payment.escrow-funded` cannot incorrectly clear a newer financial hold. The actual envelope remains unchanged.

All seven Payment events use the frozen, lowercase, `0x`-prefixed 32-byte `escrowId` and a positive `paymentRevision` within the signed 64-bit range. Transaction and receipt block hashes are serialized as lowercase `0x`-prefixed 32-byte values.

For `REORG_CONFIRMED`, `payment.funding-suspended`, `payment.refund-suspended`, and `payment.settlement-suspended` carry the same evidence fields: `operationId`, `holdId`, `transactionHash`, `receiptBlockNumber`, and `receiptBlockHash`. These identify the invalidated inclusion, not a replacement receipt. The Payment event factory obtains these values from persisted operation and hold snapshots. Funding suspension also permits `REORG_SUSPECTED` and `FUNDING_INCONSISTENT`, for which the receipt evidence fields are optional because a receipt may not yet be conclusively identified. Stage 4.6D.2B produces confirmed-reorganization events; handling uncertain RPC evidence remains part of the later monitor and execution workflows. Consumers must not interpret a provisional suspension as proof of receipt invalidation.

Blockchain amounts are represented as strings to preserve numerical precision. In addition to schema validation, consumers verify that related fields contain consistent information. For example, in a payment event, `aggregateId` must match the `paymentId` contained in the payload.

## 18. Messaging, consistency, and reliability

The following rules define the messaging and consistency requirements for the platform. The Order and Payment services use a Transactional Outbox to make local PostgreSQL business changes and their outgoing Saga events atomic; RabbitMQ then carries those events asynchronously between services. This specification is a Cycle 3 implementation requirement, not a claim of completed implementation.

- **Communication protocols:** RabbitMQ carries versioned JSON domain events over AMQP 0-9-1. Existing synchronous service APIs, including the Payment Service APIs, use gRPC/Protobuf. Each service communicates with its own database through the native PostgreSQL protocol; RabbitMQ is not a database proxy.

- **Order Service Outbox (Java):** Within one Spring-managed PostgreSQL transaction, update Order-owned business state and persist the corresponding immutable event using Namastack Outbox. Namastack's polling publisher subsequently relays committed events to RabbitMQ and retries interrupted publication. Examples include `order.placed`, `order.accepted`, and `order.rejected`.

- **Payment Service Outbox (Go):** Within the same PostgreSQL transaction as the Payment-owned business change, enqueue a River event-publication job using `InsertTx`. The job contains the complete immutable versioned event envelope and routing key. A dedicated River worker publishes the event after commit; job retries must not repeat blockchain submissions or business-state changes. This mechanism applies to `payment.escrow-funded`, `payment.escrow-safe`, `payment.funding-suspended`, `payment.refund-suspended`, `payment.settlement-suspended`, `payment.refunded`, and `payment.settled`.

- **Atomicity boundary:** Each service commits its business update and outgoing event record/job together, or commits neither. This addresses the database-commit/event-not-recorded **dual-write window** for PostgreSQL-backed Order and Payment events. The relay to RabbitMQ occurs later and is **not** in that PostgreSQL transaction. Transaction Log Tailing/CDC and distributed 2PC are not used. Database unavailability still prevents new authoritative commits.

- **Reliable publication:** Publishers use persistent messages, durable exchanges/queues, RabbitMQ publisher confirms, and appropriate mandatory routing/returned-message checks. Mark a Namastack outbox item or River publication job successful only after positive broker acceptance and the required routing verification. An unconfirmed, failed, or unroutable attempt remains eligible for retry or explicit recovery; bounded retries and failed-job visibility must be configured. The `payment.escrow-safe` event needs a test queue/binding during Cycle 3 routing verification; its permanent Delivery Service queue is introduced in Cycle 4.

- **At-least-once semantics:** A broker may accept a message while the relay crashes before recording publication success, causing the **same `eventId`** to be published again. The Outbox does not provide exactly-once transport or eliminate consumer duplicates. A later, genuinely new business event uses a new event ID and, where applicable, a newer `paymentRevision`.

- **Transactional idempotent consumers:** Validate event structure and authorization, then in one service-owned PostgreSQL transaction persist the processed `eventId`, enforce relevant unique business keys, update business state and save any resulting outgoing event/job. Commit before acknowledging RabbitMQ. A duplicate event must not repeat its business effects; a failed transaction must not acknowledge successful processing. Use manual acknowledgements, bounded retries and dead-letter handling for processing failures. The same rule applies to the Order Service's payment projections and the Payment Service's order-event handlers.

- **Event ordering and revisions:** RabbitMQ and background relays do not guarantee global event ordering. Apply the persisted, monotonically increasing `paymentRevision` to funding-related events so stale updates cannot clear a newer financial hold or regress delivery eligibility; enforce transition guards and consumer-specific revision tracking independently of event ID deduplication.

- **Service ownership:** The Order Service writes only its own PostgreSQL schema (including Namastack's outbox storage), and the Payment Service writes only its own schema (including River's durable jobs). No service modifies another service's tables. The test `delivery.completed` simulator and the future Redis-backed Delivery and Tracking Service are **not automatically covered** by these two PostgreSQL Outbox implementations.

- **Delivery-event security:** Only the authorized Delivery and Tracking Service (or the restricted trusted simulator during Cycle 3) may publish `delivery.completed`. Enforce broker authentication and publish permissions, validate incoming events, and never trust the `producer` JSON field as proof of identity. The simulator's test publication is distinct from the Order/Payment Outbox design.

- **Payment information persistence:** The Payment Service persists transaction hashes, chain IDs, receipt block numbers/hashes, token and escrow identifiers, confirmation levels, payment revisions, gas and nonce data, financial holds, reconciliation state, and processed blockchain-log checkpoints. **River's blockchain verification/recovery jobs and its event-publication jobs have separate responsibilities**; retrying a publication must not initiate another financial transfer.

- **Blockchain consistency boundary:** A PostgreSQL transaction and an Ethereum transaction cannot be made atomic by this Outbox. Go-Ethereum reconciliation, River blockchain recovery jobs, on-chain escrow state restrictions and financial holds remain necessary for uncertain submissions and chain reorganizations.

- **Payment completion:** `payment.settled` and `payment.refunded` are recorded with the verified `SETTLED`/`REFUNDED` transitions only after `L1_FINALIZED`. The resulting publication jobs are processed asynchronously; submission of a transaction or initial L2 inclusion alone is not a terminal business outcome.

- **Verification:** Inject failures during database commits, between commit and relay, during broker outages, after broker acceptance but before job/outbox completion, and during consumer acknowledgment. Verify durable recovery, bounded retry, absence of duplicate business effects, payment-revision guards, and explicit handling of unresolved events.

## 19. Deferred Cycle 4 Work and Future Production Enhancements

### Planned for Cycle 4 (Remaining Prototype Scope)

Cycle 4 will implement the delivery and real-time tracking functionality, building on the ordering and blockchain payment workflows established in the preceding cycles.

The planned scope includes:

- **Courier delivery workflow:** Support delivery operations using one predefined test courier. Dynamic courier assignment and multi-courier dispatch are excluded from the prototype.
- **Real-time location tracking:** Implement native gRPC location streaming from the Flutter Android courier application and WebSocket-based tracking for customers.
- **Delivery commencement conditions:** Require `order.accepted`, `payment.escrow-safe`, and the absence of an active financial hold before permitting delivery commencement, alongside the necessary courier pickup and delivery-state conditions.
- **Delivery completion verification:** Implement prototype-level verification based on a courier completion declaration and server-side GPS checks. This approach provides basic safeguards but does not constitute definitive proof of handover.

The predefined courier's payout wallet will remain unchanged. Dynamic assignment and dynamic payout-recipient binding are outside the Cycle 4 scope.

### Potential Production Enhancements

A potential production enhancement is automated gas reserve replenishment using the platform's accumulated EURC commissions.

In this model:

1. A portion of the EURC commissions accumulated in the gas reserve wallet would be converted into ETH through an exchange or liquidity provider.
2. The acquired ETH would replenish the gas reserve wallet.
3. The gas reserve wallet would automatically fund the operator wallet when additional ETH is required for blockchain transaction fees.

This mechanism would require external liquidity integration and appropriate security, financial, and transaction-monitoring controls. For the prototype, the gas reserve wallet will instead be funded manually using Base Sepolia test ETH obtained from faucets. Automated currency conversion is not included.

These are some other production enhancements that could be done in the future:

- **Dynamic courier dispatch and payout binding:** Availability-based assignment across multiple couriers, including secure binding of the selected courier's payout address through mechanisms such as constrained one-time binding or a payout vault.
- **Enhanced blockchain infrastructure:** Managed blockchain event indexing with durable historical replay and reorganisation handling, together with multiple independent RPC providers for improved availability.
- **Advanced failure recovery:** Automated compensation and cancellation policies for exceptional cases involving accepted orders that cannot be fulfilled, verified permanent funding loss (including exceptional business-state reversal), and authoritative Saga conflict investigation and administrative resolution.
- **Managed key signing:** Hardware-backed or managed signing solutions to reduce exposure of operational private keys.
- **Broader wallet compatibility:** Support for additional wallet providers and mobile-wallet integration.

These enhancements are not required to demonstrate the core architectural patterns and end-to-end workflows of the dissertation prototype.

## References

- Li, Z. and Wang, G. (2024). **Regulating powerful platforms: Evidence from commission fee caps**. Information Systems Research. https://doi.org/10.1287/isre.2022.0191

- Chan, H.-L., Cheung, T.-T., Choi, T.-M. and Sheu, J.-B. (2023; volume published 2025). **Sustainable successes in third-party food delivery operations in the digital platform era**. Annals of Operations Research, 355, 1419–1455. https://doi.org/10.1007/s10479-023-05266-w

- Jain, S., Felten, E. and Goldfeder, S. (2018). **Determining an optimal threshold on the online reserves of a bitcoin exchange**. Journal of Cybersecurity, 4(1), tyy003. https://doi.org/10.1093/cybsec/tyy003

- ERC-3009. **Transfer With Authorization**. https://eips.ethereum.org/EIPS/eip-3009

- Circle EURC network addresses: https://www.circle.com/eurc

- Base OP Stack finality/derivation specification: https://docs.base.org/base-chain/specs/protocol/consensus/derivation
