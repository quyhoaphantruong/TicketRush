## What is hold-sweeper cron job ? Why do we need it ?

Imagine a toy shop where you ask "Please save this toy for me in 10 minutes while I get the money." The shopkeeper puts a sticket on it: "Saved for Hoa until 14:10."

The problem is that Hoa goes home and never comes back. At 14:10 the sticket is still there, so other kids cannot pick that toy yet.

The solution is that the hold sweeper is a helper who walks around the shop every few seconds. When they find an old sticker, they remove it, and everyone can see the toy is available again.


## Goroutine or CronJob ?
+ Goroutine: the helper already works inside the shop, so they can check every few seconds.
+ CronJob: the helper has to be called in from outside, and can come once a minute at cost. Old stickers stay on longer.

=> I pick the helper inside the shop.

## What about SKIP_LOCKED ?
A busy shop has many helpers. If one is already peeling a sticker, the other skips that toy and go to the next one, so two helpers never do the same job.

In this project:

+ Toy is a seat. Sticker is a hold, with held_until
+ Shop is a inventory service
