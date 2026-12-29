package backend

import (
	"fmt"
	"strings"

	"weesk/res/utils"
)

const wskAsyncRuntimeC = `
#include <stddef.h>
#if !defined(_WIN32)
#include <ucontext.h>
#endif

#define WSK_CO_RESERVE (8u * 1024u * 1024u)
#define WSK_CO_COMMIT  (64u * 1024u)
#define WSK_CO_RUNNING 0
#define WSK_CO_PARKING 1
#define WSK_CO_PARKED  2
#define WSK_MAX_WORKERS 256

/* ================= platform ================= */
#if defined(_WIN32)
typedef SRWLOCK            wsk_mtx;
typedef CONDITION_VARIABLE wsk_cnd;
typedef HANDLE             wsk_thr;
typedef void*              wsk_ctx;
static void wsk_mtx_init(wsk_mtx* m){ InitializeSRWLock(m); }
static void wsk_mtx_lock(wsk_mtx* m){ AcquireSRWLockExclusive(m); }
static void wsk_mtx_unlock(wsk_mtx* m){ ReleaseSRWLockExclusive(m); }
static void wsk_cnd_init(wsk_cnd* c){ InitializeConditionVariable(c); }
static void wsk_cnd_wait(wsk_cnd* c, wsk_mtx* m){ SleepConditionVariableSRW(c, m, INFINITE, 0); }
static void wsk_cnd_bcast(wsk_cnd* c){ WakeAllConditionVariable(c); }
static int  wsk_ncpu(void){ SYSTEM_INFO s; GetSystemInfo(&s); return (int)s.dwNumberOfProcessors; }
typedef struct { void*(*fn)(void*); void* a; } WskBoot;
static DWORD WINAPI wsk_tramp(LPVOID p){ WskBoot b = *(WskBoot*)p; free(p); b.fn(b.a); return 0; }
static int  wsk_thr_start(wsk_thr* t, void*(*fn)(void*), void* a){
    WskBoot* b = (WskBoot*)malloc(sizeof(WskBoot));
    if (!b) return 0;
    b->fn = fn; b->a = a;
    *t = CreateThread(NULL, 0, wsk_tramp, b, 0, NULL);
    if (!*t) { free(b); return 0; }
    return 1;
}
static void wsk_thr_join(wsk_thr t){ WaitForSingleObject(t, INFINITE); CloseHandle(t); }
#else
#include <unistd.h>
#include <sys/mman.h>
typedef pthread_mutex_t wsk_mtx;
typedef pthread_cond_t  wsk_cnd;
typedef pthread_t       wsk_thr;
typedef ucontext_t      wsk_ctx;
static void wsk_mtx_init(wsk_mtx* m){ pthread_mutex_init(m, NULL); }
static void wsk_mtx_lock(wsk_mtx* m){ pthread_mutex_lock(m); }
static void wsk_mtx_unlock(wsk_mtx* m){ pthread_mutex_unlock(m); }
static void wsk_cnd_init(wsk_cnd* c){ pthread_cond_init(c, NULL); }
static void wsk_cnd_wait(wsk_cnd* c, wsk_mtx* m){ pthread_cond_wait(c, m); }
static void wsk_cnd_bcast(wsk_cnd* c){ pthread_cond_broadcast(c); }
static int  wsk_ncpu(void){ long n = sysconf(_SC_NPROCESSORS_ONLN); return n > 0 ? (int)n : 1; }
static int  wsk_thr_start(wsk_thr* t, void*(*fn)(void*), void* a){ return pthread_create(t, NULL, fn, a) == 0; }
static void wsk_thr_join(wsk_thr t){ pthread_join(t, NULL); }
#endif

/* ================= coroutine ================= */
typedef struct WskCo {
    wsk_ctx           ctx;
    void*             stack;
    int               has_ctx;
    void            (*fn)(void*);
    void*             arg;
    int               done;
	int               state;
	int               wake_pending;
    WskTryFrame*      try_stack;
    WskDeferFrame*    defer_stack;
    int               call_top;
    WskCallFrame      calls[WSK_CALL_STACK_MAX];
    struct WskCo*     next;
} WskCo;

static WSK_THREAD_LOCAL WskCo*  wsk_cur       = NULL;
static WSK_THREAD_LOCAL wsk_ctx wsk_sched_ctx;

static struct {
    wsk_mtx  m;
    wsk_cnd  wake;
    wsk_cnd  drained;
    WskCo*   head;
    WskCo*   tail;
    WskCo*   freelist;
    wsk_thr  thr[WSK_MAX_WORKERS];
    int      nthr, idle, live, stopping, inited, target, max;
} wsk_sch;

static void wsk_co_entry(void);
static void wsk_push_ready(WskCo* c);
static void wsk_grow(void);

static void wsk_tls_load(WskCo* c) {
    wsk_try_stack   = c->try_stack;
    wsk_defer_stack = c->defer_stack;
    wsk_call_stack  = c->calls;
    wsk_call_stack_top = c->call_top;
}
static void wsk_tls_save(WskCo* c) {
    c->try_stack   = wsk_try_stack;
    c->defer_stack = wsk_defer_stack;
    c->call_top    = wsk_call_stack_top;
}
static void wsk_tls_clear(void) {
    wsk_try_stack = NULL;
    wsk_defer_stack = NULL;
    wsk_call_stack = NULL;
    wsk_call_stack_top = 0;
}

#if defined(_WIN32)
static void WINAPI wsk_co_trampoline(LPVOID p) { (void)p; wsk_co_entry(); }
static void wsk_ctx_make(WskCo* c) {
if (c->has_ctx) return;
	c->stack = NULL;
	c->ctx = CreateFiberEx(WSK_CO_COMMIT, WSK_CO_RESERVE, 0, wsk_co_trampoline, NULL);
	c->has_ctx = c->ctx != NULL;
}
static void wsk_ctx_swap(wsk_ctx* save, wsk_ctx next) { *save = GetCurrentFiber(); SwitchToFiber(next); }
static void wsk_ctx_free(WskCo* c) { if (c->has_ctx) DeleteFiber(c->ctx); c->has_ctx = 0; }
#else
static void wsk_ctx_make(WskCo* c) {
if (c->has_ctx) return;
if (c->stack) return;
long ps = sysconf(_SC_PAGESIZE);
size_t guard = (ps > 0) ? (size_t)ps : 4096;
size_t total = WSK_CO_RESERVE + guard;
void* m = mmap(NULL, total, PROT_READ | PROT_WRITE,
               MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
if (m == MAP_FAILED) return;
mprotect(m, guard, PROT_NONE);
c->stack = m;
getcontext(&c->ctx);
c->ctx.uc_stack.ss_sp   = (char*)m + guard;
c->ctx.uc_stack.ss_size = WSK_CO_RESERVE;
c->ctx.uc_link = NULL;
makecontext(&c->ctx, wsk_co_entry, 0);
c->has_ctx = 1;
}
static void wsk_ctx_swap(wsk_ctx* save, wsk_ctx next) { swapcontext(save, &next); }
static void wsk_ctx_free(WskCo* c) {
if (c->stack) { munmap(c->stack, WSK_CO_RESERVE + (size_t)sysconf(_SC_PAGESIZE)); }
c->stack = NULL; c->has_ctx = 0;
}
#endif

/* переключаемся в корутину; возврат — когда она yield'нулась или завершилась */
static void wsk_switch_to_co(WskCo* c) {
    wsk_cur = c;
    wsk_tls_load(c);
    wsk_ctx_swap(&wsk_sched_ctx, c->ctx);
    wsk_tls_clear();
    wsk_cur = NULL;
}
/* из корутины обратно в планировщик */
static void wsk_yield(void) {
	WskCo* c = wsk_cur;
	wsk_mtx_lock(&wsk_sch.m);
	if (c->wake_pending && !c->done) {
        /* Разбудили до того, как мы уснули — просто продолжаем бежать. */
        c->wake_pending = 0;
        wsk_mtx_unlock(&wsk_sch.m);
        return;
    }
    c->state = WSK_CO_PARKING;
	wsk_mtx_unlock(&wsk_sch.m);
	wsk_tls_save(c);
    wsk_tls_clear();
    wsk_ctx_swap(&c->ctx, wsk_sched_ctx);
}

static void wsk_co_entry(void) {
    for (;;) {
        WskCo* c = wsk_cur;
        c->fn(c->arg);
        c->done = 1;
        wsk_yield();
    }
}

/* ================= scheduler ================= */
static void wsk_push_ready(WskCo* c) {
    c->next = NULL;
    if (wsk_sch.tail) wsk_sch.tail->next = c; else wsk_sch.head = c;
    wsk_sch.tail = c;
}
static WskCo* wsk_pop_ready(void) {
    WskCo* c = wsk_sch.head;
    if (!c) return NULL;
    wsk_sch.head = c->next;
    if (!wsk_sch.head) wsk_sch.tail = NULL;
    c->next = NULL;
    return c;
}

static void* wsk_worker(void* unused) {
    (void)unused;
#if defined(_WIN32)
    wsk_sched_ctx = ConvertThreadToFiber(NULL);
#endif
    wsk_mtx_lock(&wsk_sch.m);
    for (;;) {
        WskCo* c = wsk_pop_ready();
        if (!c) {
            if (wsk_sch.stopping) break;
            wsk_sch.idle++;
            wsk_cnd_wait(&wsk_sch.wake, &wsk_sch.m);
            wsk_sch.idle--;
            continue;
        }
		c->state = WSK_CO_RUNNING;
		wsk_mtx_unlock(&wsk_sch.m);
		wsk_switch_to_co(c);
		wsk_mtx_lock(&wsk_sch.m);
		if (c->done) {
			c->fn = NULL; c->arg = NULL;
			c->try_stack = NULL; c->defer_stack = NULL; c->call_top = 0;
			c->state = WSK_CO_RUNNING; c->wake_pending = 0;
			c->next = wsk_sch.freelist;
			wsk_sch.freelist = c;
			if (--wsk_sch.live == 0) wsk_cnd_bcast(&wsk_sch.drained);
		} else {
			c->state = WSK_CO_PARKED;
			if (c->wake_pending) {
				c->wake_pending = 0;
				wsk_push_ready(c);
				if (wsk_sch.idle > 0) wsk_cnd_bcast(&wsk_sch.wake);
				else if (wsk_sch.nthr < wsk_sch.max) wsk_grow();
			}
		}
    }
    wsk_mtx_unlock(&wsk_sch.m);
    return NULL;
}

static void wsk_grow(void) {
	if (wsk_sch.nthr >= wsk_sch.max) return;
	wsk_thr t;
	if (!wsk_thr_start(&t, wsk_worker, NULL)) {
		if (wsk_sch.nthr == 0) {
			fprintf(stderr, "async: cannot start worker thread\n");
			exit(70);
		}
		return;
	}
	wsk_sch.thr[wsk_sch.nthr++] = t;
}

static void __wsk__async_init(void) {
    static WskCallFrame main_calls[WSK_CALL_STACK_MAX];
    if (wsk_sch.inited) return;
    wsk_sch.inited = 1;
    wsk_mtx_init(&wsk_sch.m);
    wsk_cnd_init(&wsk_sch.wake);
    wsk_cnd_init(&wsk_sch.drained);
    int n = wsk_ncpu();
    if (n < 1) n = 1;
    if (n > 64) n = 64;
    wsk_sch.target = n;
    wsk_sch.max = n * 4;
    if (wsk_sch.max > WSK_MAX_WORKERS) wsk_sch.max = WSK_MAX_WORKERS;
    wsk_call_stack = main_calls;
    wsk_call_stack_top = 0;
}

static void wsk_spawn(void (*fn)(void*), void* arg) {
    __wsk__async_init();
    wsk_mtx_lock(&wsk_sch.m);
    WskCo* c = wsk_sch.freelist;
    if (c) wsk_sch.freelist = c->next;
    else {
        c = (WskCo*)calloc(1, sizeof(WskCo));
        if (!c) { wsk_mtx_unlock(&wsk_sch.m); fn(arg); return; }
        wsk_ctx_make(c);
        if (!c->has_ctx) { wsk_mtx_unlock(&wsk_sch.m); free(c); fn(arg); return; }
    }
    c->fn = fn; c->arg = arg; c->done = 0;
	c->state = WSK_CO_RUNNING; c->wake_pending = 0;
    c->try_stack = NULL; c->defer_stack = NULL; c->call_top = 0;
    wsk_sch.live++;
    wsk_push_ready(c);
    if (wsk_sch.idle > 0)                          wsk_cnd_bcast(&wsk_sch.wake);
    else if (wsk_sch.nthr < wsk_sch.target)        wsk_grow();
    wsk_mtx_unlock(&wsk_sch.m);
}

static void wsk_wake_co(WskCo* c) {
	wsk_mtx_lock(&wsk_sch.m);
	if (c->state != WSK_CO_PARKED) {
		c->wake_pending = 1;
		wsk_mtx_unlock(&wsk_sch.m);
		return;
	}
	wsk_push_ready(c);
    if (wsk_sch.idle > 0)               wsk_cnd_bcast(&wsk_sch.wake);
    else if (wsk_sch.nthr < wsk_sch.max) wsk_grow();
    wsk_mtx_unlock(&wsk_sch.m);
}

static void __wsk__async_shutdown(void) {
    if (!wsk_sch.inited) return;
    wsk_mtx_lock(&wsk_sch.m);
    while (wsk_sch.live > 0) wsk_cnd_wait(&wsk_sch.drained, &wsk_sch.m);
    wsk_sch.stopping = 1;
    wsk_cnd_bcast(&wsk_sch.wake);
    wsk_mtx_unlock(&wsk_sch.m);
    for (int i = 0; i < wsk_sch.nthr; i++) wsk_thr_join(wsk_sch.thr[i]);
    while (wsk_sch.freelist) {
        WskCo* n = wsk_sch.freelist->next;
        wsk_ctx_free(wsk_sch.freelist);
        free(wsk_sch.freelist);
        wsk_sch.freelist = n;
    }
}

/* ================= future ================= */
typedef struct WskFuture {
    _Atomic int   state;      /* 0 pending, 1 ready */
    int           refs;
    int           taken;
    size_t        size;
    void        (*dtor)(void*);
    WskCo*        waiter;
    wsk_mtx       mtx;
    wsk_cnd       cv;
    max_align_t   data[];
} WskFuture;

static WskFuture* wsk_future_new(size_t size, void (*dtor)(void*)) {
    WskFuture* f = (WskFuture*)malloc(sizeof(WskFuture) + size);
    if (!f) return NULL;
    atomic_init(&f->state, 0);
    f->refs = 2; f->taken = 0; f->size = size; f->dtor = dtor; f->waiter = NULL;
    wsk_mtx_init(&f->mtx);
    wsk_cnd_init(&f->cv);
    return f;
}

static void wsk_future_destroy(WskFuture* f) { free(f); }

static int wsk_future_ready(WskFuture* f) {
    return !f || atomic_load_explicit(&f->state, memory_order_acquire);
}

static void wsk_future_publish(WskFuture* f, const void* value) {
    if (!f) return;
    wsk_mtx_lock(&f->mtx);
    WskCo* w = NULL;
    if (f->refs > 1) {
        memcpy((void*)f->data, value, f->size);
        atomic_store_explicit(&f->state, 1, memory_order_release);
        wsk_cnd_bcast(&f->cv);
        w = f->waiter; f->waiter = NULL;
    } else if (f->dtor) {
        f->dtor((void*)value);
    }
    int dead = (--f->refs == 0);
    wsk_mtx_unlock(&f->mtx);
    if (w) wsk_wake_co(w);
    if (dead) wsk_future_destroy(f);
}

static void wsk_future_take(WskFuture* f, void* dst, size_t size) {
    if (!f) return;
    wsk_mtx_lock(&f->mtx);
    while (!atomic_load_explicit(&f->state, memory_order_acquire)) {
        if (wsk_cur) {
            f->waiter = wsk_cur;
            wsk_mtx_unlock(&f->mtx);
            wsk_yield();                    /* отдаём ядро, не крутимся */
            wsk_mtx_lock(&f->mtx);
        } else {
            wsk_cnd_wait(&f->cv, &f->mtx);  /* main: парк потока */
        }
    }
    memcpy(dst, (const void*)f->data, size);
    f->taken = 1;
    int dead = (--f->refs == 0);
    wsk_mtx_unlock(&f->mtx);
    if (dead) wsk_future_destroy(f);
}

static void wsk_future_release(WskFuture* f) {
    if (!f) return;
    wsk_mtx_lock(&f->mtx);
    int dead = (--f->refs == 0);
    if (dead && !f->taken && f->dtor &&
        atomic_load_explicit(&f->state, memory_order_acquire))
        f->dtor((void*)f->data);
    wsk_mtx_unlock(&f->mtx);
    if (dead) wsk_future_destroy(f);
}
`

func (cg *CodeGenerator) writeAsyncRuntime() {
	cg.writeLine("// ==== Weesk async: stackful coroutines + M:N scheduler ====")
	cg.writeLine(wskAsyncRuntimeC)
	cg.writeLine("")
}

func asyncDtorName(cname string) string { return "__wsk__dtor_" + cname }

func (cg *CodeGenerator) generateAsyncWrappers() {
	asyncFns := []IRFunction{}
	for _, fn := range cg.IR.Functions {
		if fn.IsAsync && fn.Name != "main" {
			asyncFns = append(asyncFns, fn)
		}
	}
	if len(asyncFns) == 0 {
		return
	}

	cg.writeLine("// ==== Async task bodies (run inside a coroutine) ====")
	cg.writeLine("")

	for _, fn := range asyncFns {
		ctxName := "__wsk__async_ctx_" + fn.CName
		runName := "__wsk__async_run_" + fn.CName
		startName := "__wsk__async_start_" + fn.CName

		outType := cg.typeToC(fn.ReturnType)
		if fn.ReturnType == "void" {
			outType = "wsk_int"
		}

		if isSkHeapType(fn.ReturnType) {
			cg.writeLine(fmt.Sprintf("static void %s(void* p) {", asyncDtorName(fn.CName)))
			cg.writeLine("    " + cg.freeOpForType(fn.ReturnType, "(*("+outType+"*)p)"))
			cg.writeLine("}")
			cg.writeLine("")
		}

		cg.writeLine(fmt.Sprintf("typedef struct %s {", ctxName))
		cg.writeLine("    WskFuture* fut;")
		for i, p := range fn.Params {
			cg.writeLine(fmt.Sprintf("    %s arg%d;", cg.typeToC(p.Type), i))
		}
		cg.writeLine(fmt.Sprintf("} %s;", ctxName))
		cg.writeLine("")

		cg.writeLine(fmt.Sprintf("static void %s(void* __p) {", runName))
		cg.writeLine(fmt.Sprintf("    %s* c = (%s*)__p;", ctxName, ctxName))
		cg.writeLine("    WskTryFrame frame;")
		cg.writeLine("    wsk_try_push(&frame);")
		cg.writeLine("    if (setjmp(frame.env) != 0) {")
		cg.writeLine("        void* err = frame.error;")
		cg.writeLine("        wsk_try_pop(&frame);")
		cg.writeLine("        const char* __t = *(const char**)err;")
		cg.writeLine(fmt.Sprintf("        fprintf(stderr, \"Panicked with error (%%s) in async function '%s'\\n\", __t);", fn.Name))
		cg.writeLine("        exit(1);")
		cg.writeLine("    }")

		argList := []string{}
		for i, p := range fn.Params {
			if p.IsRef || p.IsThis {
				argList = append(argList, fmt.Sprintf("&c->arg%d", i))
			} else {
				argList = append(argList, fmt.Sprintf("c->arg%d", i))
			}
		}
		argStr := strings.Join(argList, ", ")

		if fn.ReturnType == "void" {
			cg.writeLine(fmt.Sprintf("    %s(%s);", fn.CName, argStr))
			cg.writeLine("    wsk_try_pop(&frame);")
			cg.emitAsyncArgFrees(&fn)
			cg.writeLine("    wsk_int __r = wsk_int_new(0);")
			cg.writeLine("    wsk_future_publish(c->fut, &__r);")
		} else {
			cg.writeLine(fmt.Sprintf("    %s __r = %s(%s);", outType, fn.CName, argStr))
			cg.writeLine("    wsk_try_pop(&frame);")
			cg.emitAsyncArgFrees(&fn)
			cg.writeLine("    if (c->fut) {")
			cg.writeLine("        wsk_future_publish(c->fut, &__r);")
			cg.writeLine("    } else {")
			switch {
			case fn.ReturnType == "string":
				cg.writeLine("        if (__r.value) { free(__r.value); __r.value = NULL; }")
			case utils.IsArrayType(fn.ReturnType) || fn.ReturnType == "arr":
				cg.writeLine("        wsk_array_deep_free(__r.value); __r.value = NULL;")
			case fn.ReturnType == "dict":
				cg.writeLine("        wsk_dict_deep_free(__r.value); __r.value = NULL;")
			case fn.ReturnType == "Object":
				cg.writeLine("        wsk_object_deep_free(__r.value); __r.value = NULL;")
			case fn.ReturnType == "any" || utils.IsUnionType(fn.ReturnType):
				cg.writeLine("        wsk_any_deep_free(&__r);")
			}
			cg.writeLine("    }")
		}
		cg.writeLine("    free(c);")
		cg.writeLine("}")
		cg.writeLine("")

		startParams := []string{"WskFuture* fut"}
		for _, p := range fn.Params {
			startParams = append(startParams, fmt.Sprintf("%s %s", cg.typeToC(p.Type), p.Name))
		}
		cg.writeLine(fmt.Sprintf("static void %s(%s) {", startName, strings.Join(startParams, ", ")))
		cg.writeLine(fmt.Sprintf("    %s* c = (%s*)malloc(sizeof(%s));", ctxName, ctxName, ctxName))
		cg.writeLine("    c->fut = fut;")
		for i, p := range fn.Params {
			if p.IsRef || p.IsThis {
				if p.Type == "Object" {
					cg.writeLine(fmt.Sprintf("    c->arg%d = wsk_object_deref_copy(%s);", i, p.Name))
				} else {
					cg.writeLine(fmt.Sprintf("    c->arg%d = *%s;", i, p.Name))
				}
				continue
			}
			cg.writeLine(fmt.Sprintf("    c->arg%d = %s;", i, cg.asyncArgCopyExpr(p.Type, p.Name)))
		}
		cg.writeLine(fmt.Sprintf("    wsk_spawn(%s, c);", runName))
		cg.writeLine("}")
		cg.writeLine("")
	}
}

func (cg *CodeGenerator) slotFor(v string) string {
	if cg.curSlots == nil || v == "" {
		return ""
	}
	return cg.curSlots[v]
}

func (cg *CodeGenerator) collectAsyncSlots(fn *IRFunction) {
	cg.curSlots = make(map[string]string)
	cg.curSlotList = nil
	for _, ins := range fn.Instructions {
		if ins.Op != OpAwaitStart || ins.Arg1 == "" {
			continue
		}
		if _, ok := cg.curSlots[ins.Arg1]; ok {
			continue
		}
		name := fmt.Sprintf("__wsk__fut%d", len(cg.curSlotList))
		cg.curSlots[ins.Arg1] = name
		cg.curSlotList = append(cg.curSlotList, name)
	}
}
