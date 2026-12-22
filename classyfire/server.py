"""ClassyFire sidecar for CTS-Lite: a small HTTP server in front of the worker pool

    POST /classify   JSON list of SMILES in, one result per SMILES out, in input order
    GET  /health     200 once every worker has loaded the classifier, 503 before
"""

import json
import logging
import os
import signal
import sys
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from workers import WorkerPool

MAX_BATCH = 100
MAX_BODY_BYTES = 1 << 20

log = logging.getLogger("classyfire-sidecar")
pool = None


class Handler(BaseHTTPRequestHandler):
    server_version = "classyfire-sidecar"

    def _json(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _error(self, status, message):
        self._json(status, {"error": message})

    def do_GET(self):
        if self.path != "/health":
            return self._error(HTTPStatus.NOT_FOUND, "not found")
        ready = pool.ready
        status = HTTPStatus.OK if ready else HTTPStatus.SERVICE_UNAVAILABLE
        self._json(status, {"ready": ready, "version": pool.version, "workers": pool.size})

    def do_POST(self):
        if self.path != "/classify":
            return self._error(HTTPStatus.NOT_FOUND, "not found")
        try:
            length = int(self.headers.get("Content-Length", ""))
        except ValueError:
            return self._error(HTTPStatus.LENGTH_REQUIRED, "Content-Length required")
        if length > MAX_BODY_BYTES:
            return self._error(HTTPStatus.REQUEST_ENTITY_TOO_LARGE, f"body over {MAX_BODY_BYTES} bytes")
        try:
            smiles_list = json.loads(self.rfile.read(length))
        except (ValueError, UnicodeDecodeError):
            return self._error(HTTPStatus.BAD_REQUEST, "body is not JSON")
        if not isinstance(smiles_list, list) or not all(isinstance(s, str) for s in smiles_list):
            return self._error(HTTPStatus.BAD_REQUEST, "body must be a JSON list of SMILES strings")
        if not smiles_list:
            return self._error(HTTPStatus.BAD_REQUEST, "no SMILES given")
        if len(smiles_list) > MAX_BATCH:
            return self._error(HTTPStatus.BAD_REQUEST, f"at most {MAX_BATCH} SMILES per call")
        if not pool.ready:
            return self._error(HTTPStatus.SERVICE_UNAVAILABLE, "workers are still starting")

        started = time.monotonic()
        futures = [pool.submit(s) for s in smiles_list]
        results = []
        for future in futures:
            result = future.result()
            result["classyfire_version"] = pool.version
            results.append(result)
        log.info("classified %d in %.2fs", len(results), time.monotonic() - started)
        self._json(HTTPStatus.OK, results)

    def log_message(self, format, *args):
        # The /classify summary above is enough, per-request access lines would flood the log
        pass


def main():
    global pool
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s", stream=sys.stderr)
    host = os.environ.get("CLASSYFIRE_HOST", "127.0.0.1")
    port = int(os.environ.get("CLASSYFIRE_PORT", "8000"))
    workers = int(os.environ.get("CLASSYFIRE_WORKERS", "2"))
    timeout_s = float(os.environ.get("CLASSYFIRE_TIMEOUT_S", "30"))
    if workers < 1 or timeout_s <= 0:
        sys.exit("CLASSYFIRE_WORKERS must be at least 1 and CLASSYFIRE_TIMEOUT_S more than 0")

    from importlib.metadata import version

    log.info("classyfire %s: %d workers, %gs timeout per molecule, listening on %s:%d",
             version("classyfire"), workers, timeout_s, host, port)
    pool = WorkerPool(workers, timeout_s)
    server = ThreadingHTTPServer((host, port), Handler)
    server.daemon_threads = True

    # ECS stops a container with SIGTERM, exit through the finally so workers are stopped
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
        pool.close()
        log.info("stopped")


if __name__ == "__main__":
    main()
