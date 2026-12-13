# Сборка сервера для хостинга (Render, Railway, любой Docker).
# Данные (data/*.json) в образ не попадают: на хостинге их кладут
# секретными файлами, а путь к ним задаёт DATA_DIR.
FROM golang:1.25 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /server .

FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=build /server /app/server
COPY web /app/web
ENV PORT=8080
EXPOSE 8080
CMD ["/app/server"]
