/* helloapp -- links against libfoo at *runtime* through /usr/lib/libfoo.so.1,
   which lets the test suite prove the dependency really is required. */
#include <dlfcn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

int main(void) {
    const char *root = getenv("SCRAB_ROOT");
    char path[512];
    snprintf(path, sizeof path, "%s/usr/lib/libfoo.so.1", (root && *root) ? root : "");
    void *h = dlopen(path, RTLD_NOW);
    if (!h) {
        printf("helloapp: cannot load %s: %s\n", path, dlerror());
        return 1;
    }
    int (*foo)(void) = (int (*)(void))dlsym(h, "foo");
    if (!foo) {
        printf("helloapp: libfoo has no foo()\n");
        return 1;
    }
    printf("helloapp: libfoo says %d\n", foo());
    return 0;
}
