"""Long-lived ClassyFire worker processes shared by every /classify request

Each worker is its own process that loads the classifier once and then answers one
SMILES at a time over a pipe.
A molecule that runs past the timeout gets its worker killed and replaced.
"""

import logging
import multiprocessing
import queue
import threading
import time
from concurrent.futures import Future

log = logging.getLogger("classyfire-sidecar")

# How long a new worker may take to load the classifier before it counts as failed
WORKER_START_TIMEOUT_S = 120
# Wait between attempts when a worker fails to start
WORKER_RESTART_BACKOFF_S = 5

RANK_FIELDS = ("kingdom", "superclass", "class", "subclass", "direct_parent", "description")

# spawn, not fork: the parent runs threads, and a fresh interpreter keeps the parent small
_ctx = multiprocessing.get_context("spawn")


def empty_result(status, inchikey=""):
    """A result with no classification, only its status"""
    result = {"status": status, "inchikey": inchikey}
    for field in RANK_FIELDS:
        result[field] = ""
    return result


def _classify_one(smiles):
    """Classify one SMILES inside a worker, the same steps the wheel's own UI takes"""
    from rdkit import Chem, rdBase

    from classyfire.chem_utils.functional_group_utils import is_valid_input
    from classyfire.classifier.chemical_classifier import _CLASSIFIER
    from classyfire.classifier.molecule import prepare_molecule
    from classyfire.cli import failure_status

    with rdBase.BlockLogs():
        parsed = Chem.MolFromSmiles(smiles) if smiles.strip() else None
    if parsed is None:
        return empty_result("invalid_smiles")
    if not is_valid_input(smiles):
        # failure_status reads an empty dict as no_match, so it gets the all-NULL record
        # the batch classifier gives a rejected input
        status = failure_status(smiles, {"direct_parent": "NULL"})
        return empty_result(status, Chem.MolToInchiKey(parsed) or "")

    mol = prepare_molecule(smiles)
    classification = _CLASSIFIER.classify(mol)
    if classification is None or classification.direct_parent is None:
        return empty_result("no_match", mol.inchikey or "")
    return {
        "status": "classified",
        "inchikey": mol.inchikey or "",
        "kingdom": classification.kingdom or "",
        "superclass": classification.super_class or "",
        "class": classification.class_name or "",
        "subclass": classification.sub_class or "",
        "direct_parent": classification.direct_parent or "",
        "description": classification.structure_based_description or "",
    }


def _worker_main(conn):
    """Worker process: load the classifier, report ready, then answer SMILES until the pipe closes"""
    import traceback

    import classyfire
    from classyfire.classifier.chemical_classifier import _CLASSIFIER  # Loads the ontology

    version = classyfire.__version__
    # One classification up front so the first real request pays no lazy loading
    _classify_one("CN1C=NC2=C1C(=O)N(C(=O)N2C)C")
    conn.send(("ready", version))
    while True:
        try:
            smiles = conn.recv()
        except (EOFError, OSError):
            return
        try:
            result = _classify_one(smiles)
        except Exception:
            traceback.print_exc()
            result = empty_result("error")
        conn.send(("result", result))


class _Worker:
    """One worker process and the parent's end of its pipe"""

    def __init__(self):
        self.conn, child_conn = _ctx.Pipe()
        self.proc = _ctx.Process(target=_worker_main, args=(child_conn,), daemon=True)
        self.proc.start()
        child_conn.close()

    def wait_ready(self):
        """The classifier version once the worker has loaded, None if it died or took too long"""
        if not self.conn.poll(WORKER_START_TIMEOUT_S):
            return None
        try:
            kind, version = self.conn.recv()
        except (EOFError, OSError):
            return None
        return version if kind == "ready" else None

    def stop(self):
        if self.proc.is_alive():
            self.proc.kill()
        self.proc.join()
        self.conn.close()


class WorkerPool:
    """A fixed number of warm workers fed from one FIFO queue"""

    def __init__(self, workers, timeout_s):
        self.size = workers
        self.timeout_s = timeout_s
        self.version = ""
        self._jobs = queue.Queue()
        self._started = 0
        self._started_lock = threading.Lock()
        self._closed = threading.Event()
        self._slots = []
        for slot in range(workers):
            thread = threading.Thread(target=self._run_slot, args=(slot,), daemon=True, name=f"worker-{slot}")
            self._slots.append(thread)
            thread.start()

    @property
    def ready(self):
        """True once every worker has loaded the classifier at least once"""
        with self._started_lock:
            return self._started == self.size

    def submit(self, smiles):
        """Queue one SMILES, the Future resolves to its result dict"""
        future = Future()
        self._jobs.put((smiles, future))
        return future

    def close(self):
        self._closed.set()
        for _ in self._slots:
            self._jobs.put(None)

    def _start_worker(self, slot, first):
        """Start a worker for this slot, retrying until one loads"""
        while not self._closed.is_set():
            started = time.monotonic()
            worker = _Worker()
            version = worker.wait_ready()
            if version is not None:
                log.info("worker %d ready in %.1fs (pid %d)", slot, time.monotonic() - started, worker.proc.pid)
                if first:
                    with self._started_lock:
                        self.version = version
                        self._started += 1
                return worker
            log.error("worker %d failed to start, retrying in %ds", slot, WORKER_RESTART_BACKOFF_S)
            worker.stop()
            time.sleep(WORKER_RESTART_BACKOFF_S)
        return None

    def _run_slot(self, slot):
        """Dispatcher for one worker: send it jobs, enforce the timeout, replace it when it dies"""
        worker = self._start_worker(slot, first=True)
        while worker is not None:
            job = self._jobs.get()
            if job is None:
                worker.stop()
                return
            smiles, future = job
            started = time.monotonic()
            try:
                worker.conn.send(smiles)
                answered = worker.conn.poll(self.timeout_s)
                if answered:
                    _kind, result = worker.conn.recv()
            except (EOFError, OSError, BrokenPipeError):
                answered, result = True, None

            if answered and result is not None:
                future.set_result(result)
                continue
            if answered:
                log.error("worker %d died on %r", slot, smiles)
                future.set_result(empty_result("error"))
            else:
                log.warning("worker %d timed out after %.0fs on %r, replacing it",
                            slot, time.monotonic() - started, smiles)
                future.set_result(empty_result("timeout"))
            worker.stop()
            worker = self._start_worker(slot, first=False)

