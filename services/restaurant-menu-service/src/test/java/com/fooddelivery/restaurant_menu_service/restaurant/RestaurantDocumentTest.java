
package com.fooddelivery.restaurant_menu_service.restaurant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import java.util.UUID;
import org.junit.jupiter.api.Test;

class RestaurantDocumentTest {
    @Test
    void newRestaurantReceivesUuidIdentifier() {
        RestaurantDocument restaurant =
                new RestaurantDocument(
                        "owner-123",
                        "Test Restaurant"
                );

        String restaurantId = restaurant.getId();

        assertNotNull(restaurantId);
        assertEquals(
                UUID.fromString(restaurantId).toString(),
                restaurantId
        );
    }

    @Test
    void differentRestaurantsReceiveDifferentIdentifiers() {
        RestaurantDocument first =
                new RestaurantDocument(
                        "owner-123",
                        "Restaurant A"
                );

        RestaurantDocument second =
                new RestaurantDocument(
                        "owner-123",
                        "Restaurant B"
                );

        assertNotEquals(
                first.getId(),
                second.getId()
        );
    }
}
