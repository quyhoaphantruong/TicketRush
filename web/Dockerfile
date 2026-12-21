# Dev server image for the TicketRush frontend (Vite, with the API proxy).
# Not a production image: Phase 5 serves the built files from S3 + CloudFront.
FROM node:22-alpine

WORKDIR /app

COPY package.json package-lock.json ./
RUN npm ci

COPY . .

EXPOSE 5173
# --host: listen on all interfaces so the port is reachable from outside the container.
CMD ["npx", "vite", "--host", "0.0.0.0", "--port", "5173"]
