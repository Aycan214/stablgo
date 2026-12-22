/* What WASI's C library lacks and libpg_query uses. */
#include <errno.h>
#include <setjmp.h>
#ifndef sigsetjmp
#define sigjmp_buf jmp_buf
#define sigsetjmp(buf, savemask) setjmp(buf)
#define siglongjmp(buf, val) longjmp(buf, val)
#endif
#ifndef EHOSTDOWN
#define EHOSTDOWN 112
#endif
