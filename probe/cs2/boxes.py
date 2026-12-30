import struct,sys
p=sys.argv[1]
b=open(p,'rb').read()
print('len',len(b),'head',b[:16])
o=0
while o+8<=len(b):
    n=struct.unpack('>I',b[o:o+4])[0]; typ=b[o+4:o+8].decode('latin1','replace')
    print(o,n,typ)
    if n==0: break
    if n==1:
        if o+16>len(b): break
        n=struct.unpack('>Q',b[o+8:o+16])[0]
    if n<8 or o+n>len(b):
        print('  incomplete/truncated: need',n,'have',len(b)-o); break
    o+=n
