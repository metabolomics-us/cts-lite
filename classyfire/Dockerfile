# ClassyFire sidecar for CTS-Lite, built and pushed by build-push.sh
FROM python:3.12-slim@sha256:df5f432ededef71dda688441d1e57f631b2427541ac6cce5cf65da41745d3f76

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

WORKDIR /app

# The one wheel in wheel/ (build-push.sh checks there is exactly one), so an update only swaps the file
COPY wheel/classyfire-*.whl /tmp/
RUN pip install /tmp/classyfire-*.whl && rm /tmp/classyfire-*.whl

COPY server.py workers.py smoke_test.py ./

RUN useradd --system --no-create-home classyfire
USER classyfire

# Bound to localhost: only containers in the same ECS task can reach it
ENV CLASSYFIRE_HOST=127.0.0.1 \
    CLASSYFIRE_PORT=8000

CMD ["python", "server.py"]
