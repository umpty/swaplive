import http.client, os, sys, threading, time

host, port, name, seconds, path = sys.argv[1], int(sys.argv[2]), sys.argv[3], float(sys.argv[4]), sys.argv[5]
workers = int(sys.argv[6]) if len(sys.argv) > 6 else 8
seen, failed, lock = {}, [], threading.Lock()
stop = time.time() + seconds


def work():
    while time.time() < stop and not os.path.exists("/root/work/stop"):
        try:
            conn = http.client.HTTPConnection(host, port, timeout=20)
            body = b"x" * 200000 if path == "/upload" else None
            conn.request("POST" if body else "GET", path, body=body, headers={"Host": name})
            response = conn.getresponse()
            data = response.read().decode().strip()
            conn.close()
            with lock:
                if response.status == 200:
                    seen[data.split()[0]] = seen.get(data.split()[0], 0) + 1
                else:
                    failed.append(response.status)
        except Exception as error:
            with lock:
                failed.append(type(error).__name__)


threads = [threading.Thread(target=work) for _ in range(workers)]
for t in threads:
    t.start()
for t in threads:
    t.join()
print("served", seen, "failed", len(failed), failed[:5])
sys.exit(1 if failed else 0)
