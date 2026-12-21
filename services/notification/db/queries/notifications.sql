-- name: InsertNotification :exec
INSERT INTO notifications (message_id, event_type, booking_id, user_id, recipient, subject)
VALUES (@message_id, @event_type, @booking_id, @user_id, @recipient, @subject);

-- name: ListNotificationsByBooking :many
SELECT * FROM notifications
WHERE booking_id = @booking_id
ORDER BY sent_at, message_id;
