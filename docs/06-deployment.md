# Deployment

## AWS (Phase 5)

![TicketRush AWS deployment diagram](diagrams/deployment-aws.png)

Editable source: [deployment-aws.drawio](diagrams/deployment-aws.drawio)

## Explaination
+ A request comes to CloudFront. It will serve static files from S# and sends /api/* to the load balancer, which passes it to the gateway pods. 
+ Public subnets contains only load balancer and Nat Gateway. Pods and databases sit in private subnets which prevent other from reaching directly from the internet.
+ 

