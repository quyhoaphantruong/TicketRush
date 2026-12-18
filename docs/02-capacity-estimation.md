## Normal day
DAU (Daily Active Users) is 50k users
Reads/Writes Ratio is 10:1
Request per second: 5 * 10 ^ 5 / 10 ^ 5 = 5 req/s

## Flash day
DAU (Daily Active Users) is 500k users, 50k seats
Reads/Writes Ratio is 100:1
Assume that 500k users in the first minute, each making about 10 requests: 
500k users * 10 requests / 60s = 80k requests/s

## Storage
Event (10KB) * Seats (400 bytes) * Bookings (10k) = 10 ^ 4 * 4 * 10 ^ 2 * 10 ^ 4 = 8 * 10 ^ 10 = 80GB/year

Over 10 years, we would need 800GB ~= 1TB

## Takeaways
From the estimation above, we can conclude:
+ **Each seat gets about 10 buyers**. There are 50k seats and 500k users
+ **One event get all the traffic** (a hot partition). Spreading data over more database shards doesn't help.
+ **The seat map must be served from the cache**, not read from Postgres on every request.

=> The storage is not the problem. One Postgres instance per service is enough, no need for sharding. The hard part is throughput and contention during flash sales.