# Data Model

User Service
+ User(id, username, email, password_hash)

Catalog Service
+ Seat(id, venue_id, seat_number, seat_type, row_label)
+ Venue(id, name, address, city)
+ Event(id, venue_id, name, starts_at, sales_open_at, status) -- ENUM STATUS(ACTIVE, INACTIVE)

Inventory Service
+ Ticket(seat_id, event_id, hold_id, booking_id, price_cent, currency, status, held_until) -- ENUM STATUS(AVAILABLE, HELD, BOOKED) on primary_key(seat_id, event_id)
+ Seat_Hold(id, user_id, event_id, expire_at, status) -- ENUM STATUS(ACTIVE, CONFIRMED, RELEASED, EXPIRED)

Booking service
+ Booking(id, user_id, event_id, hold_id, status, total_cents, currency, idempotency_key) -- ENUM STATUS(PENDING_PAYMENT, CONFIRMED, CANCELLED, EXPIRED, REFUNDED)
+ Booking_Item(booking_id, seat_id, price_cents)

Payment Service
+ Payment(id, booking_id, amount_cents, currency, status, idempotency_key, provider_ref) -- ENUM STATUS(PENDING, SUCCEEDED, FAILED, REFUNDED)
+ Refund(id, payment_id, amount_cents, status) -- ENUM STATUS(SUCCEEDED, FAILED)

Other utlities tables
+ Outbox(id, aggregate_id, event_type, payload) -- written in the same db as the transaction, will be relay by Kafka
+ Processed_Message(message_id, processed_at) -- used for consumer dedup