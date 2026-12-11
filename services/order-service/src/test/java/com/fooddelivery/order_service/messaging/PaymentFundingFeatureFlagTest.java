
package com.fooddelivery.order_service.messaging;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.mockito.Mockito.mock;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;
import org.springframework.boot.test.context.assertj.AssertableApplicationContext;

class PaymentFundingFeatureFlagTest {
    private static final String FUNDED_FLAG =
            "order.messaging.escrow-funded-consumer-enabled";
    private static final String SUSPENDED_FLAG =
            "order.messaging.funding-suspended-consumer-enabled";
    private final ApplicationContextRunner contextRunner =
            new ApplicationContextRunner()
                    .withUserConfiguration(
                            EscrowFundedConsumer.class,
                            FundingSuspendedConsumer.class)
                    .withBean(
                            PaymentFundingListenerSupport.class,
                            () -> mock(
                                    PaymentFundingListenerSupport.class));

    @Test
    void bothConsumersDisabledByDefault() {
        assertConsumerRegistration(false, false);
    }

    @Test
    void bothConsumersExplicitlyDisabled() {
        verifyConfiguration(false, false);
    }

    @Test
    void onlyEscrowFundedConsumerEnabled() {
        verifyConfiguration(true, false);
    }

    @Test
    void onlyFundingSuspendedConsumerEnabled() {
        verifyConfiguration(false, true);
    }

    @Test
    void bothConsumersEnabled() {
        verifyConfiguration(true, true);
    }

    private void verifyConfiguration(
            boolean fundedEnabled,
            boolean suspendedEnabled) {
        contextRunner
                .withPropertyValues(
                        FUNDED_FLAG + "=" + fundedEnabled,
                        SUSPENDED_FLAG + "=" + suspendedEnabled)
                .run(context ->
                        assertConsumerRegistration(
                                context,
                                fundedEnabled,
                                suspendedEnabled));
    }

    private void assertConsumerRegistration(
            boolean fundedEnabled,
            boolean suspendedEnabled) {
        contextRunner.run(context ->
                assertConsumerRegistration(
                        context,
                        fundedEnabled,
                        suspendedEnabled));
    }

    private void assertConsumerRegistration(
            AssertableApplicationContext context,
            boolean fundedEnabled,
            boolean suspendedEnabled) {
        assertEquals(
                fundedEnabled ? 1 : 0,
                context.getBeansOfType(
                        EscrowFundedConsumer.class).size());
        assertEquals(
                suspendedEnabled ? 1 : 0,
                context.getBeansOfType(
                        FundingSuspendedConsumer.class).size());
    }
}
