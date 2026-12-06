// Build-host signing helper for Yapper persistent local code signing.
// Feeds Security.framework the identity from the dedicated private keychain directly,
// without altering the system trust store or the user's login keychain search list.
#include <arpa/inet.h>
#import <Foundation/Foundation.h>
#import <Security/Security.h>

extern const CFStringRef kSecCodeSignerIdentity, kSecCodeSignerIdentifier, kSecCodeSignerRequirements,
                         kSecCodeSignerFlags, kSecCodeSignerRequireTimestamp, kSecCodeSignerEntitlements;
extern OSStatus SecCodeSignerCreate(CFDictionaryRef, SecCSFlags, CFTypeRef *);
extern OSStatus SecCodeSignerAddSignatureWithErrors(CFTypeRef, SecStaticCodeRef, SecCSFlags, CFErrorRef *);

static void check(OSStatus status, NSString *operation) {
    if (status == errSecSuccess) return;
    NSLog(@"%@: %@ (%d)", operation, CFBridgingRelease(SecCopyErrorMessageString(status, NULL)), (int)status);
    exit(1);
}

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        if (argc != 5 && argc != 6) {
            fprintf(stderr, "usage: signer <keychain-path> <target-path> <identifier> <cert-sha1> [entitlements-plist]\n");
            return 2;
        }
        SecKeychainRef keychain = NULL;
        check(SecKeychainOpen(argv[1], &keychain), @"Opening signing keychain");
        NSDictionary *query = @{(__bridge id)kSecClass: (__bridge id)kSecClassIdentity,
                                (__bridge id)kSecMatchSearchList: @[(__bridge id)keychain],
                                (__bridge id)kSecReturnRef: @YES};
        CFTypeRef identity = NULL;
        check(SecItemCopyMatching((__bridge CFDictionaryRef)query, &identity), @"Finding signing identity");

        NSString *targetPath = @(argv[2]);
        NSString *identifier = @(argv[3]);
        NSString *req = [NSString stringWithFormat:@"designated => identifier \"%@\" and certificate leaf = H\"%@\"",
                         identifier, @(argv[4])];

        NSMutableDictionary *params = [@{
            (__bridge id)kSecCodeSignerIdentity: (__bridge id)identity,
            (__bridge id)kSecCodeSignerIdentifier: identifier,
            (__bridge id)kSecCodeSignerRequirements: req,
            (__bridge id)kSecCodeSignerFlags: @(kSecCodeSignatureRuntime),
            (__bridge id)kSecCodeSignerRequireTimestamp: @NO,
        } mutableCopy];

        // Entitlements only when given (the app): Sparkle's nested code and the DMG are signed without any.
        if (argc == 6) {
            NSError *readError = nil;
            NSData *entitlements = [NSData dataWithContentsOfFile:@(argv[5]) options:0 error:&readError];
            if (!entitlements ||
                ![[NSPropertyListSerialization propertyListWithData:entitlements options:0 format:NULL error:&readError]
                    isKindOfClass:[NSDictionary class]]) {
                NSLog(@"Reading entitlements %s: %@", argv[5], readError);
                return 1;
            }
            uint32_t header[] = {htonl(0xfade7171), htonl((uint32_t)entitlements.length + 8)};
            NSMutableData *blob = [NSMutableData dataWithBytes:header length:sizeof(header)];
            [blob appendData:entitlements];
            params[(__bridge id)kSecCodeSignerEntitlements] = blob;
        }

        CFTypeRef signer = NULL;
        check(SecCodeSignerCreate((__bridge CFDictionaryRef)params, 0, &signer), @"Creating signer");
        SecStaticCodeRef code = NULL;
        NSURL *url = [NSURL fileURLWithPath:targetPath];
        check(SecStaticCodeCreateWithPath((__bridge CFURLRef)url, 0, &code), @"Opening target");
        CFErrorRef error = NULL;
        OSStatus status = SecCodeSignerAddSignatureWithErrors(signer, code, 0, &error);
        if (error) NSLog(@"%@", CFBridgingRelease(error));
        check(status, @"Signing");
    }
    return 0;
}
