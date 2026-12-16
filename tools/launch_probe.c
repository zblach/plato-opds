#include <errno.h>
#include <stdio.h>
#include <string.h>

#ifndef PROBE_LOG_PATH
#define PROBE_LOG_PATH "/mnt/onboard/.adds/plato/bin/opds/launch_probe.log"
#endif

/*
 * Temporary device-side launch diagnostic. Copy this over plato-opds only
 * for one run, then inspect launch_probe.log beside the executable over USB.
 * It deliberately avoids Rust, GLIBC, OPDS settings, and network activity.
 */
int main(int argc, char **argv) {
    FILE *log = fopen(PROBE_LOG_PATH, "w");
    if (log) {
        fprintf(log, "probe reached main; argc=%d\n", argc);
        for (int i = 0; i < argc; ++i) {
            fprintf(log, "argv[%d]=%s\n", i, argv[i]);
        }
        fclose(log);
    }

    puts("{\"type\":\"notify\",\"message\":\"OPDS launch probe ran\"}");
    fflush(stdout);

    if (!log) {
        fprintf(stderr, "probe could not write sentinel: %s\n", strerror(errno));
        return 2;
    }
    return 0;
}
