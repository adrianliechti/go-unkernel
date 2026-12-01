# Reviewed AArch64 EL0 families for differential testing. This is a project
# test profile. Crypto families additionally require their advertised feature.
adc adcs add adds adr adrp and ands asr b bl blr br bic bics bfm
cbnz cbz ccmn ccmp clz cls cmn cmp csel csinc csinv csneg eon eor extr
ldar ldaxr ldp ldr ldrb ldrh ldrsb ldrsh ldrsw ldur ldxr lsl lsr
madd msub movk movn movz mul orn orr rbit ret rev rev16 rev32 ror
sbc sbcs sbfm sdiv smaddl smulh stlr stlxr stp str strb strh stur stxr
sub subs tbnz tbz tst ubfm udiv umaddl umulh
cas ldadd ldclr ldeor ldset ldsmax ldsmin ldumax ldumin swp
crc32b crc32cb crc32h crc32ch crc32w crc32cw crc32x crc32cx
bif bit bsl cmeq cmge cmgt cmhi cmhs cnt ext not rev64 sabd shadd
shl sli smax smin sqadd sqsub srhadd sri sshr tbl tbx trn1 trn2
uabd uhadd umax umin uqadd uqsub urhadd ushr uzp1 uzp2 zip1 zip2
fabs fadd fcmp fcsel fcvt fcvtzs fdiv fmadd fmax fmaxnm fmin fminnm
fmov fmul fneg fnmul frintm frintn frintp frintz fsqrt fsub scvtf ucvtf
aesd aese aesimc aesmc pmull sha1c sha1h sha1m sha1p sha1su0 sha1su1
sha256h sha256h2 sha256su0 sha256su1 sha512h sha512h2 sha512su0 sha512su1
eor3 rax1 xar bcax
