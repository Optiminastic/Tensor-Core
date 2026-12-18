# Tensor-Core - Go / Gin. Multi-stage: build a static binary, ship it on a
# minimal base. Migrations are embedded in the binary (internal/db/migrations).
FROM golang:1.25 AS build
# nodynamic: the HEIC decoder (github.com/gen2brain/heic) otherwise tries a
# system libheif through purego, which links the binary against the system
# loader even with CGO_ENABLED=0 - and the distroless image has no loader, so
# the API died with "exec /app/api: no such file or directory" (2026-12-18).
# With the tag it uses its embedded WASM build only, and the binary is static.
ENV GOFLAGS=-tags=nodynamic
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate
# Operational commands, for running by hand in the container.
#
# rerender re-enqueues model builds for jobs already in the queue. A render is
# scheduled when a job is CREATED, so making a product generated - as DNPF just
# became - does not reach the orders already waiting. Without this binary the
# only remedy on a deployed host was to wait for new orders.
#
# loadtemplates registers .scad files as design templates, for replacing one
# without a browser.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/rerender ./cmd/rerender
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/loadtemplates ./cmd/loadtemplates
# replate is rerender's other half. rerender rebuilds a job's MODEL; the bed's
# merged plate is a snapshot taken when the bed formed, so a corrected model
# never reaches a locked bed without this. Shipping one without the other means
# fixing the models and still printing the old geometry.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/replate ./cmd/replate
# unpinfamily clears the printer family stamped on jobs already in the queue.
# The render path no longer stamps one, but the backlog still carries "A2L" and
# would keep going to a fifth of the fleet until it cleared.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/unpinfamily ./cmd/unpinfamily
# The runtime image has no dynamic loader: refuse to ship a binary that needs one.
# A failed build leaves the running container in place; a dynamic binary would
# crash-loop it.
RUN for b in /out/*; do if readelf -l "$b" | grep -q INTERP; then echo "$b is dynamically linked" >&2; exit 1; fi; done

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/api /app/api
COPY --from=build /out/seed /app/seed
COPY --from=build /out/migrate /app/migrate
COPY --from=build /out/rerender /app/rerender
COPY --from=build /out/loadtemplates /app/loadtemplates
COPY --from=build /out/replate /app/replate
COPY --from=build /out/unpinfamily /app/unpinfamily
EXPOSE 8001
USER nonroot:nonroot

# One binary, and it migrates AND seeds itself.
#
# The obvious shape - ENTRYPOINT ["/app/migrate && /app/api"] - cannot work
# here: the base is distroless, so there is no shell to chain them, and an
# exec-form ENTRYPOINT runs exactly one program.
#
# /app/migrate and /app/seed still ship, but do not count on running them by
# hand: no shell also means no `docker exec` and no Coolify terminal, which
# answers "No shell (bash/sh) is available in this container". The seed was a
# manual post-deploy step on that basis for a long time, and the result was a
# production ADMIN who could not see two pages because the permissions behind
# them had never reached the database. So the API seeds at startup too; see
# RUN_SEED.
#
# So the API applies pending migrations itself at startup, before it opens the
# pool. Without that, every deploy shipped a binary built from current code
# against whatever schema the database last had, and one missing column made
# every `SELECT *` fail instantly - a 500 in about a millisecond with nothing
# in the log. RUN_MIGRATIONS=false opts out where a separate step owns the
# schema, or where replicas must not race to migrate.
ENTRYPOINT ["/app/api"]
