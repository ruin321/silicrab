#include <stdio.h>
#include <sys/utsname.h>

int main(void) {
    struct utsname u;
    uname(&u);
    printf("Hello from Silicrab Linux -- Silicon + Carbon = SiC\n");
    printf("kernel: %s %s %s\n", u.sysname, u.release, u.machine);
    printf("this binary was installed by scrab, and it is statically linked:\n");
    printf("the 0.1 image ships no libc yet, so shared libraries come later.\n");
    return 0;
}
