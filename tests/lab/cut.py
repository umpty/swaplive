import os, signal, subprocess, sys, time

marker = sys.argv[1]
proc = subprocess.Popen(["git", "push", "live", "main"], stderr=subprocess.PIPE, stdout=subprocess.DEVNULL, text=True, start_new_session=True)
if marker == "START":
    time.sleep(0.15)
else:
    for line in proc.stderr:
        if marker in line:
            break
os.killpg(proc.pid, signal.SIGKILL)
proc.wait()
print("cut at", marker)
