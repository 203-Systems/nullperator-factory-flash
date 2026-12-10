/* Generic 203 Systems Native macOS Standalone Desktop Window Host (Cocoa + WKWebView)
 * Parameterized via -DAPP_TITLE, -DCORE_BIN, -DSPLASH_SUBTITLE.
 * Targets macOS 10.15+ Intel (x86_64) & macOS 11.0+ Apple Silicon (arm64) as a Universal binary.
 */
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <libgen.h>
#include <mach-o/dyld.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#ifndef APP_TITLE
#define APP_TITLE "203 / MYSTRIX 2"
#endif
#ifndef CORE_BIN
#define CORE_BIN "MystrixFlasher-core"
#endif
#ifndef SPLASH_SUBTITLE
#define SPLASH_SUBTITLE "INITIALIZING MYSTRIX 2 FLASHER…"
#endif

@interface FactoryAppDelegate : NSObject <NSApplicationDelegate, NSWindowDelegate, WKScriptMessageHandler>
@property(nonatomic, strong) NSWindow *window;
@property(nonatomic, strong) WKWebView *webView;
@property(nonatomic, strong) NSTask *backendTask;
@property(nonatomic, copy) NSString *coreBinaryPath;
@end

@implementation FactoryAppDelegate

- (NSColor *)paperWhiteColor {
    return [NSColor colorWithSRGBRed:0xF4 / 255.0 green:0xF4 / 255.0 blue:0xF1 / 255.0 alpha:1.0];
}
- (NSColor *)inkBlackColor {
    return [NSColor colorWithSRGBRed:0x0B / 255.0 green:0x0B / 255.0 blue:0x0C / 255.0 alpha:1.0];
}

- (void)applyWindowTheme:(BOOL)isDark {
    if (!self.window) return;
    if (isDark) {
        self.window.appearance = [NSAppearance appearanceNamed:NSAppearanceNameDarkAqua];
        self.window.backgroundColor = [self inkBlackColor];
    } else {
        self.window.appearance = [NSAppearance appearanceNamed:NSAppearanceNameAqua];
        self.window.backgroundColor = [self paperWhiteColor];
    }
}

- (void)userContentController:(WKUserContentController *)userContentController
      didReceiveScriptMessage:(WKScriptMessage *)message {
    if ([message.name isEqualToString:@"themeChanged"] && [message.body isKindOfClass:[NSString class]]) {
        BOOL dark = [(NSString *)message.body isEqualToString:@"dark"];
        dispatch_async(dispatch_get_main_queue(), ^{ [self applyWindowTheme:dark]; });
    }
}

- (void)setupMenus {
    NSMenu *menubar = [[NSMenu alloc] init];
    NSMenuItem *appItem = [[NSMenuItem alloc] init];
    [menubar addItem:appItem];
    [NSApp setMainMenu:menubar];

    NSString *title = @APP_TITLE;
    NSMenu *appMenu = [[NSMenu alloc] initWithTitle:title];
    [appMenu addItemWithTitle:[NSString stringWithFormat:@"退出 %@", title]
                       action:@selector(terminate:)
                keyEquivalent:@"q"];
    [appItem setSubmenu:appMenu];

    NSMenuItem *editItem = [[NSMenuItem alloc] init];
    [menubar addItem:editItem];
    NSMenu *editMenu = [[NSMenu alloc] initWithTitle:@"编辑"];
    [editMenu addItemWithTitle:@"剪切" action:@selector(cut:) keyEquivalent:@"x"];
    [editMenu addItemWithTitle:@"拷贝" action:@selector(copy:) keyEquivalent:@"c"];
    [editMenu addItemWithTitle:@"粘贴" action:@selector(paste:) keyEquivalent:@"v"];
    [editMenu addItemWithTitle:@"全选" action:@selector(selectAll:) keyEquivalent:@"a"];
    [editItem setSubmenu:editMenu];
}

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    [self setupMenus];
    NSRect frame = NSMakeRect(0, 0, 1180, 820);
    NSUInteger style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                       NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable |
                       NSWindowStyleMaskFullSizeContentView;
    self.window = [[NSWindow alloc] initWithContentRect:frame
                                              styleMask:style
                                                backing:NSBackingStoreBuffered
                                                  defer:NO];
    self.window.title = @APP_TITLE;
    self.window.titleVisibility = NSWindowTitleHidden;
    self.window.titlebarAppearsTransparent = YES;
    self.window.minSize = NSMakeSize(880, 620);
    self.window.delegate = self;
    [self applyWindowTheme:NO];
    [self.window center];

    WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
    WKUserContentController *ucc = [[WKUserContentController alloc] init];
    [ucc addScriptMessageHandler:self name:@"themeChanged"];
    WKUserScript *flagScript = [[WKUserScript alloc] initWithSource:@"window.__MACOS_NATIVE_SHELL__ = true;"
                                                      injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                   forMainFrameOnly:YES];
    [ucc addUserScript:flagScript];
    cfg.userContentController = ucc;

    self.webView = [[WKWebView alloc] initWithFrame:self.window.contentView.bounds configuration:cfg];
    self.webView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
    [self.webView setValue:@NO forKey:@"drawsBackground"];
    [self.window.contentView addSubview:self.webView];

    NSString *splash = [NSString stringWithFormat:
        @"<!DOCTYPE html><html><head><meta charset='utf-8'><style>"
         "body{margin:0;height:100vh;display:flex;align-items:center;justify-content:center;"
         "background:#F4F4F1;color:#0B0B0C;font-family:-apple-system,sans-serif;}"
         ".box{display:flex;flex-direction:column;align-items:center;gap:14px;}"
         ".sub{font-family:ui-monospace,Menlo,monospace;font-size:11px;letter-spacing:.18em;color:#6A6A66;}"
         "</style></head><body><div class='box'>"
         "<svg width='82' viewBox='26 30 272 112'><path fill='currentColor' fill-rule='evenodd' "
         "d='M32.5 32 L112.6 32 L60.8 104.7 L106.5 139.7 L27.3 139.7 L77.9 66.5 Z "
         "M123.6 32 L201.6 32 L201.6 139.7 L123.6 139.7 Z M131.3 38.3 L194.0 81.5 L194.0 133.6 L131.3 90.3 Z "
         "M216.4 32 L295.25 32 L295.25 139.7 L216.4 139.7 L216.4 131.2 L286.9 131.2 L238.5 86.1 L287.4 40.4 L216.4 40.4 Z'/></svg>"
         "<div class='sub'>%s</div></div></body></html>", SPLASH_SUBTITLE];
    [self.webView loadHTMLString:splash baseURL:nil];

    [self.window makeKeyAndOrderFront:nil];
    [NSApp activateIgnoringOtherApps:YES];
    [self launchBackendAndConnect];
}

- (void)launchBackendAndConnect {
    NSPipe *outPipe = [NSPipe pipe];
    NSTask *task = [[NSTask alloc] init];
    task.executableURL = [NSURL fileURLWithPath:self.coreBinaryPath];
    task.arguments = @[ @"--no-browser", @"--port", @"0" ];
    task.standardOutput = outPipe;
    task.standardError = [NSPipe pipe];

    NSError *err = nil;
    if (![task launchAndReturnError:&err]) {
        NSString *msg = [NSString stringWithFormat:@"<body style='font-family:-apple-system;padding:40px'>启动内核失败：%@</body>",
                         err.localizedDescription ?: @"unknown error"];
        [self.webView loadHTMLString:msg baseURL:nil];
        return;
    }
    self.backendTask = task;

    NSFileHandle *reader = outPipe.fileHandleForReading;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSMutableData *acc = [NSMutableData data];
        NSURL *targetURL = nil;
        while (!targetURL) {
            NSData *chunk = [reader availableData];
            if (chunk.length == 0) break;
            [acc appendData:chunk];
            NSString *txt = [[NSString alloc] initWithData:acc encoding:NSUTF8StringEncoding];
            if (!txt) continue;
            NSRange rng = [txt rangeOfString:@"http://127.0.0.1:"];
            if (rng.location != NSNotFound) {
                NSString *tail = [txt substringFromIndex:rng.location];
                NSRange nl = [tail rangeOfCharacterFromSet:[NSCharacterSet newlineCharacterSet]];
                if (nl.location != NSNotFound) {
                    NSString *urlStr = [[tail substringToIndex:nl.location]
                        stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
                    if (![urlStr hasSuffix:@"/"]) urlStr = [urlStr stringByAppendingString:@"/"];
                    targetURL = [NSURL URLWithString:[urlStr stringByAppendingString:@"?native=macos"]];
                }
            }
        }
        if (targetURL) {
            dispatch_async(dispatch_get_main_queue(), ^{
                NSURLRequest *req = [NSURLRequest requestWithURL:targetURL
                                                     cachePolicy:NSURLRequestReloadIgnoringLocalCacheData
                                                 timeoutInterval:30.0];
                [self.webView loadRequest:req];
            });
        }
    });
}

- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)sender { return YES; }

- (void)applicationWillTerminate:(NSNotification *)notification {
    if (self.backendTask && self.backendTask.isRunning) {
        [self.backendTask terminate];
        [self.backendTask waitUntilExit];
    }
}

@end

int main(int argc, char *argv[]) {
    char exePath[4096];
    uint32_t size = sizeof(exePath);
    if (_NSGetExecutablePath(exePath, &size) != 0) return 1;
    char realExe[4096];
    if (!realpath(exePath, realExe)) {
        strncpy(realExe, exePath, sizeof(realExe) - 1);
        realExe[sizeof(realExe) - 1] = '\0';
    }
    char dirBuf[4096];
    strncpy(dirBuf, realExe, sizeof(dirBuf) - 1);
    dirBuf[sizeof(dirBuf) - 1] = '\0';
    char *dir = dirname(dirBuf);

    char corePath[4096];
    snprintf(corePath, sizeof(corePath), "%s/%s", dir, CORE_BIN);

    for (int i = 1; i < argc; i++) {
        if (strncmp(argv[i], "--", 2) == 0 || strcmp(argv[i], "-h") == 0 || strcmp(argv[i], "-version") == 0) {
            argv[0] = corePath;
            execv(corePath, argv);
            perror("execv core");
            return 1;
        }
    }

    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        [app setActivationPolicy:NSApplicationActivationPolicyRegular];
        FactoryAppDelegate *delegate = [[FactoryAppDelegate alloc] init];
        delegate.coreBinaryPath = [NSString stringWithUTF8String:corePath];
        [app setDelegate:delegate];
        [app run];
    }
    return 0;
}
