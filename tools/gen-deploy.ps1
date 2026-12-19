$docs = Join-Path $PSScriptRoot "../docs/diagrams"
$file = "$docs\deployment-aws.drawio"
$png = "$docs\deployment-aws.png"
$script:c = New-Object System.Collections.Generic.List[string]
function Esc($s) { $s.Replace('&','&amp;').Replace('<','&lt;').Replace('>','&gt;').Replace('"','&quot;') }
function Add-Box($id,$label,$x,$y,$w,$h,$style) {
  $script:c.Add("<mxCell id=`"$id`" value=`"$(Esc $label)`" style=`"$style`" vertex=`"1`" parent=`"1`"><mxGeometry x=`"$x`" y=`"$y`" width=`"$w`" height=`"$h`" as=`"geometry`"/></mxCell>")
}
function Add-Link($id,$src,$dst,$label,$sx,$sy,$tx,$ty,$extra,$pts) {
  $p = ''
  if ($pts) { $p = '<Array as="points">' + (($pts | ForEach-Object { "<mxPoint x=`"$($_[0])`" y=`"$($_[1])`"/>" }) -join '') + '</Array>' }
  $st = "edgeStyle=orthogonalEdgeStyle;rounded=1;html=1;endArrow=block;endFill=1;strokeColor=#333333;fontSize=11;labelBackgroundColor=#ffffff;exitX=$sx;exitY=$sy;exitDx=0;exitDy=0;exitPerimeter=0;entryX=$tx;entryY=$ty;entryDx=0;entryDy=0;entryPerimeter=0;$extra"
  $script:c.Add("<mxCell id=`"$id`" value=`"$(Esc $label)`" style=`"$st`" edge=`"1`" parent=`"1`" source=`"$src`" target=`"$dst`"><mxGeometry relative=`"1`" as=`"geometry`">$p</mxGeometry></mxCell>")
}
$bottom = 'verticalLabelPosition=bottom;verticalAlign=top;align=center;'
$top    = 'verticalLabelPosition=top;verticalAlign=bottom;align=center;'
$left   = 'labelPosition=left;verticalLabelPosition=middle;verticalAlign=middle;align=right;spacingRight=6;'
$right  = 'labelPosition=right;verticalLabelPosition=middle;verticalAlign=middle;align=left;spacingLeft=6;'
function Add-Aws($id,$label,$x,$y,$icon,$color,$pos) {
  Add-Box $id $label $x $y 56 56 "sketch=0;outlineConnect=0;fontColor=#232F3E;fillColor=$color;strokeColor=#ffffff;html=1;fontSize=12;fontStyle=1;aspect=fixed;shape=mxgraph.aws4.resourceIcon;resIcon=mxgraph.aws4.$icon;$pos"
}
function Sub($t,$s) { "$t<br><span style=`"font-weight:normal;font-size:10px`">$s</span>" }
$frame = 'rounded=0;html=1;verticalAlign=top;align=left;spacingLeft=8;spacingTop=2;fontStyle=1;fontSize=12;'
$box = 'rounded=1;arcSize=8;whiteSpace=wrap;html=1;fontStyle=1;fontSize=12;'

Add-Box title 'TicketRush - Deployment Diagram (AWS, Phase 5)' 20 0 800 36 'text;html=1;fontSize=20;fontStyle=1;align=left;verticalAlign=middle;'
Add-Box aws 'AWS Cloud - one region' 150 50 1500 970 "${frame}fillColor=none;strokeColor=#232F3E;fontColor=#232F3E;"
Add-Box vpc 'VPC - spans 2 Availability Zones' 180 230 1200 770 "${frame}fillColor=none;strokeColor=#8C4FFF;fontColor=#8C4FFF;"
Add-Box pub 'Public subnets' 200 265 1160 110 "${frame}fillColor=#F2F6E8;strokeColor=#7AA116;fontColor=#4D6B0E;"
Add-Box app 'Private app subnets' 200 395 1160 400 "${frame}fillColor=#E6F6F7;strokeColor=#00A4A6;fontColor=#007A7C;"
Add-Box eks 'EKS cluster - spot nodes, added by Karpenter' 215 425 1130 355 "${frame}fillColor=#ffffff;strokeColor=#ED7100;fontColor=#B85600;"
Add-Box data 'Private data subnets' 200 815 1160 170 "${frame}fillColor=#E6F6F7;strokeColor=#00A4A6;fontColor=#007A7C;"

Add-Box users 'Users' 50 103 30 60 "shape=umlActor;html=1;outlineConnect=0;fontStyle=1;$bottom"
Add-Aws r53 'Route 53' 200 105 'route_53' '#8C4FFF' $top
Add-Aws cf 'CloudFront' 620 105 'cloudfront' '#8C4FFF' $top
Add-Aws s3 'S3 (web app, seat layout)' 860 105 's3' '#7AA116' $top
Add-Aws alb 'Application Load Balancer' 620 292 'elastic_load_balancing' '#8C4FFF' $right
Add-Aws nat 'NAT Gateway' 1180 292 'nat_gateway' '#8C4FFF' $left
Add-Aws ses 'SES (email)' 1480 292 'simple_email_service' '#DD344C' $bottom
Add-Aws ecr 'ECR (images)' 1480 440 'ecr' '#ED7100' $bottom
Add-Aws sm 'Secrets Manager' 1480 662 'secrets_manager' '#DD344C' $bottom

$ns = 'rounded=1;arcSize=3;dashed=1;html=1;verticalAlign=top;align=left;spacingLeft=8;spacingTop=2;fontSize=11;fontStyle=1;fillColor=#F7F9FC;strokeColor=#326CE5;fontColor=#326CE5;'
Add-Box nsapp 'namespace: ticketrush' 230 460 632 300 $ns
Add-Box gw (Sub 'gateway (via Ingress)' 'JWT, rate limiting, routing - 2 to 10 pods, HPA') 245 492 602 48 "${box}fillColor=#f5f5f5;strokeColor=#666666;"
Add-Box svcs 'one Deployment + ClusterIP Service each' 240 566 612 186 'rounded=0;html=1;verticalAlign=top;align=left;spacingLeft=6;fontSize=10;fontColor=#666666;fillColor=#ffffff;strokeColor=#BBBBBB;'
$pods = @(
 @('waiting','waiting-room','2 to 10 pods, HPA','#ffe6cc','#d79b00'),
 @('user','user','2 to 5 pods, HPA','#d5e8d4','#82b366'),
 @('catalog','catalog','2 to 10 pods, HPA','#dae8fc','#6c8ebf'),
 @('inventory','inventory','3 to 20 pods, HPA<br>+ hold sweeper (goroutine)','#fff2cc','#d6b656'),
 @('booking','booking','2 to 10 pods, HPA','#e1d5e7','#9673a6'),
 @('payment','payment','2 to 6 pods, HPA','#f8cecc','#b85450'),
 @('notif','notification','1 to 10 pods,<br>KEDA (Kafka lag)','#eeeeee','#666666'))
for ($i=0; $i -lt 7; $i++) {
  $q = $pods[$i]; $x = 248 + 151*($i % 4); $y = 590 + 80*[math]::Floor($i/4)
  Add-Box $q[0] (Sub $q[1] $q[2]) $x $y 143 70 "${box}fillColor=$($q[3]);strokeColor=$($q[4]);"
}
Add-Box nskafka 'namespace: kafka' 905 460 170 300 $ns
Add-Box kafka (Sub 'Kafka (Strimzi)' '3 brokers, StatefulSet<br>EBS volume per broker') 920 560 140 100 "${box}fillColor=#333333;strokeColor=#333333;fontColor=#ffffff;"
Add-Box obs (Sub 'ns: observability' 'Prometheus, Grafana, Loki,<br>Tempo, OTel Collector') 1095 460 235 70 "${box}fillColor=#F7F9FC;strokeColor=#326CE5;dashed=1;"
Add-Box argo (Sub 'ns: argocd' 'deploys what is in Git') 1095 545 235 50 "${box}fillColor=#F7F9FC;strokeColor=#326CE5;dashed=1;"
Add-Box plat (Sub 'Cluster add-ons' 'External Secrets Operator<br>AWS Load Balancer Controller<br>KEDA, Karpenter, EBS CSI driver<br>Pod Identity (AWS permissions)') 1095 610 235 150 "${box}fillColor=#F7F9FC;strokeColor=#326CE5;dashed=1;"

Add-Aws rds1 'RDS Postgres - primary<br>AZ-a, one database per service' 420 865 'rds' '#C925D1' $bottom
Add-Aws rds2 'RDS standby<br>AZ-b' 640 865 'rds' '#C925D1' $bottom
Add-Aws red1 'ElastiCache Redis<br>primary, AZ-a' 790 865 'elasticache' '#C925D1' $bottom
Add-Aws red2 'Redis replica<br>AZ-b' 1010 865 'elasticache' '#C925D1' $bottom

Add-Box stripe (Sub 'Stripe' '(test mode)') 1700 180 120 50 'rounded=1;whiteSpace=wrap;html=1;dashed=1;fillColor=#ffffff;strokeColor=#999999;fontStyle=1;fontSize=12;'
Add-Box gh 'GitHub + Actions' 1732 440 56 56 "dashed=0;outlineConnect=0;html=1;fontSize=12;fontStyle=1;shape=mxgraph.weblogos.github;$top"

Add-Link l1 users r53 'DNS' 1 0.5 0 0.5 '' $null
Add-Link l2 users cf 'HTTPS' 1 0.8 0 0.75 '' @(@(110,151),@(110,190),@(560,190),@(560,147))
Add-Link l3 cf s3 'static files' 1 0.5 0 0.5 '' $null
Add-Link l4 cf alb '/api/*' 0.5 1 0.5 0 '' $null
Add-Link l5 alb gw '' 0.5 1 0.6694 0 '' $null
Add-Link l6 gw svcs '' 0.5 1 0.5 0 '' $null
Add-Link l7 nsapp nskafka '' 1 0.5 0 0.5 'startArrow=block;startFill=1;strokeColor=#E07B00;dashed=1;' $null
Add-Link l8 nsapp rds1 'SQL' 0.3449 1 0.5 0 '' $null
Add-Link l9 nsapp red1 'cache, queue' 0.9304 1 0.5 0 '' $null
Add-Link l10 rds1 rds2 'sync copy' 1 0.5 0 0.5 'dashed=1;strokeColor=#C925D1;' $null
Add-Link l11 red1 red2 'async copy' 1 0.5 0 0.5 'dashed=1;strokeColor=#C925D1;' $null
Add-Link l12 eks nat 'outbound' 0.8788 0 0.5 1 '' $null
Add-Link l13 nat ses 'send email' 1 0.5 0 0.5 '' $null
Add-Link l14 nat stripe 'charge' 0.5 0 0 0.5 '' @(,@(1208,205))
Add-Link l15 gh ecr 'push image' 0 0.5 1 0.5 'strokeColor=#1565C0;' $null
Add-Link l16 ecr eks 'pull image' 0 0.5 1 0.1211 'strokeColor=#1565C0;' $null
Add-Link l17 argo gh 'watches manifests' 1 0.5 0.5 1 'strokeColor=#1565C0;' @(,@(1760,570))
Add-Link l18 plat sm 'read secrets' 1 0.5333 0 0.5 '' $null

Add-Box legend '<b>Arrows</b>: black = request traffic, blue = CI/CD, dashed orange = Kafka events, dashed purple = replication.<br><b>Stripe webhooks</b> come back in through CloudFront and the load balancer, like any other request.<br><b>Pod counts</b> are starting guesses. Replace them with numbers from the k6 load test in Phase 6. Pods are spread across both AZs.' 150 1040 1500 72 'rounded=1;arcSize=4;html=1;whiteSpace=wrap;align=left;verticalAlign=middle;spacing=10;fontSize=12;fillColor=#ffffff;strokeColor=#999999;'

$xml = '<mxfile host="drawio"><diagram id="deploy" name="Deployment (AWS)"><mxGraphModel adaptiveColors="auto" grid="1" gridSize="10" page="1" pageWidth="1850" pageHeight="1130"><root><mxCell id="0"/><mxCell id="1" parent="0"/>' + "`n" + ($script:c -join "`n") + "`n" + '</root></mxGraphModel></diagram></mxfile>'
$null = [xml]$xml
[IO.File]::WriteAllText($file, $xml, (New-Object Text.UTF8Encoding($false)))
$exe = Join-Path (Get-AppxPackage draw.io.draw.ioDiagrams).InstallLocation 'app\draw.io.exe'
$p = Start-Process $exe -ArgumentList @('-x','-f','png','-s','2','-b','10','--disable-gpu','-o',"`"$png`"","`"$file`"") -PassThru -Wait -WindowStyle Hidden
"exit $($p.ExitCode) png $(Test-Path $png)"
