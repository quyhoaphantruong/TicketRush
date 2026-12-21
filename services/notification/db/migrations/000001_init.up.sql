-- processed_messages: one row per Kafka message (event_id) that has been handled. The
-- handler inserts it first, in the same transaction that records the email, so a message
-- delivered twice is skipped the second time (docs/adr/kafka.md).
CREATE TABLE processed_messages (
    message_id   uuid        PRIMARY KEY,
    processed_at timestamptz NOT NULL DEFAULT now()
);

-- notifications: a log of every email sent, for support ("did the customer get it?").
-- One row per message; message_id is also the email's Message-ID.
CREATE TABLE notifications (
    message_id  uuid        PRIMARY KEY REFERENCES processed_messages (message_id),
    event_type  text        NOT NULL,
    booking_id  uuid        NOT NULL,
    user_id     uuid        NOT NULL,
    recipient   text        NOT NULL,
    subject     text        NOT NULL,
    sent_at     timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX notifications_booking_id_idx ON notifications (booking_id);
